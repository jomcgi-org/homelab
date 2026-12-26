defmodule Mesh.StreamProxy do
  @moduledoc """
  Owns the lease and admission registry. Each Bandit request process owns
  exactly one Mint socket. Killing that process interrupts both directions,
  even while blocked reading an upload or writing to a slow client.
  """
  use GenServer
  import Plug.Conn
  alias Mesh.{Policy, Principal, RouteSync, UpstreamTls}
  alias Mesh.Ingress.{Browser, ExtAuthz, Headers}
  alias ThousandIsland.Socket
  alias Mint.HTTP
  require Mint.HTTP

  @hop ~w(connection keep-alive proxy-authenticate proxy-authorization te trailer transfer-encoding upgrade content-length)
  @handoff_ms 5_000
  @lookup_ms 5_000

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  def renew_lease(server \\ __MODULE__) do
    {proxy, sync} = GenServer.call(server, :authority)
    fresh_at = RouteSync.authority_time(route_sync: sync)
    GenServer.call(proxy, {:renew, fresh_at})
  catch
    :exit, _ -> :expired
  end

  def expire_lease(server \\ __MODULE__), do: GenServer.call(server, :expire)
  def lease_valid?(server \\ __MODULE__), do: GenServer.call(server, :valid)
  def active_stream_count(server \\ __MODULE__), do: GenServer.call(server, :count)

  # The opaque handle is minted by Headers for each successful check. A
  # forged route header alone must never grant access to the proxy listener.
  def grant(request, decision, opts) do
    [handle] = Headers.values(decision.set_headers, "x-mesh-charge-handle")
    grant = {request.host, request.method, request.path, decision.route, decision.principal}
    GenServer.call(server(opts), {:grant, handle, grant})
  end

  def challenge(request, response, opts) do
    handle = Base.url_encode64(:crypto.strong_rand_bytes(24), padding: false)
    grant = {request.host, request.method, request.path, :deny, response}
    with :ok <- GenServer.call(server(opts), {:grant, handle, grant}), do: {:ok, handle}
  end

  def take_grant(conn, opts) do
    with [handle] <- get_req_header(conn, "x-mesh-charge-handle"),
         {host, method, path, route, result} <- GenServer.call(server(opts), {:take, handle}),
         true <- {host, method, path} == {conn.host, conn.method, conn.request_path} do
      authorized(conn, route, result, opts)
    else
      _ -> :error
    end
  end

  @doc """
  Finds the open stream whose upstream request carried this charge handle, on
  this node or a connected one. Returns promptly on the first matching peer so
  a slow peer cannot stall admission. A handle ends with its stream.
  """
  @spec lookup_charge_handle(String.t(), keyword()) :: {:ok, map()} | :error
  def lookup_charge_handle(handle, opts \\ []) do
    name = server(opts)

    with :error <- local_charge_handle(handle, name) do
      remote_charge_handle(handle, name, Node.list())
    end
  end

  defp remote_charge_handle(_handle, _name, []), do: :error

  defp remote_charge_handle(handle, name, peers) do
    caller = self()
    tag = make_ref()

    pids =
      for peer <- peers do
        spawn(fn ->
          reply =
            try do
              :erpc.call(peer, __MODULE__, :local_charge_handle, [handle, name], @lookup_ms)
            catch
              _, _ -> :error
            end

          send(caller, {tag, reply})
        end)
      end

    try do
      await_first_handle(tag, length(pids), System.monotonic_time(:millisecond) + @lookup_ms)
    after
      Enum.each(pids, &Process.exit(&1, :kill))
    end
  end

  defp await_first_handle(_tag, 0, _deadline), do: :error

  defp await_first_handle(tag, pending, deadline) do
    remaining = max(deadline - System.monotonic_time(:millisecond), 0)

    receive do
      {^tag, {:ok, stream}} -> {:ok, stream}
      {^tag, _} -> await_first_handle(tag, pending - 1, deadline)
    after
      remaining -> :error
    end
  end

  @doc false
  def local_charge_handle(handle, server) do
    GenServer.call(server, {:charge_handle, handle}, @lookup_ms)
  catch
    :exit, _ -> :error
  end

  defp authorized(_, :deny, response, _), do: {:deny, response}

  defp authorized(conn, route, principal, opts) do
    with [id] when id == route.route_id <- get_req_header(conn, "x-mesh-route-id"),
         {:ok, current} <- RouteSync.lookup_route(id, opts),
         true <- RouteSync.same_grant?(current, route),
         {:ok, verified} <- RouteSync.ensure_endpoint(current, opts),
         true <- RouteSync.same_grant?(verified, route),
         {:ok, headers} <- Headers.sanitize_request(conn.req_headers, verified, principal, opts) do
      {:ok, Map.merge(headers, %{route: verified, principal: principal})}
    else
      _ -> :error
    end
  end

  defp server(opts), do: opts[:stream_proxy] || __MODULE__
  defp now, do: System.monotonic_time(:millisecond)
  defp wall_time, do: System.system_time(:millisecond)

  @impl true
  def init(opts) do
    Process.flag(:trap_exit, true)

    opts =
      Keyword.merge(opts,
        route_sync: opts[:route_sync] || RouteSync,
        route_table: opts[:route_table] || :mesh_route_sync,
        table: opts[:policy_table] || opts[:table] || :mesh_policy_store
      )

    sync = GenServer.whereis(opts[:route_sync])
    ref = Process.monitor(sync)
    :ok = RouteSync.subscribe(self(), opts)
    ttl = opts[:lease_ttl_ms] || 20_000

    handler = {__MODULE__, opts[:name] || self()}
    :telemetry.detach(handler)
    :ok = :telemetry.attach(handler, [:mesh, :policy, :reload], &__MODULE__.on_policy/4, self())

    state = %{
      handler: handler,
      authority: sync,
      disabled: false,
      cuts: :ets.new(:terminating_streams, [:private]),
      streams: :ets.new(:active_streams, [:private]),
      # Charge handle that the upstream received => stream ID.
      handles: :ets.new(:stream_charge_handles, [:private]),
      grants: %{},
      sync: ref,
      ttl: ttl,
      deadline: nil,
      timer: nil,
      opts: opts
    }

    if opts[:auto_renew], do: heartbeat(self(), sync, opts, ttl)
    {:ok, renew(state, RouteSync.authority_time(opts))}
  end

  @impl true
  def terminate(_, state) do
    :telemetry.detach(state.handler)
    expire(state)
    :ok
  end

  @doc false
  def on_policy(_, _, metadata, proxy) do
    if metadata[:result] == :ok, do: send(proxy, {:policy_reload, wall_time()})
  end

  # A blocked control plane cannot stall expiry in this GenServer. The
  # heartbeat belongs to this specific subscription and dies with it.
  defp heartbeat(proxy, sync, opts, ttl) do
    spawn_link(fn ->
      ref = Process.monitor(proxy)
      beat(proxy, sync, opts, max(div(ttl, 3), 1), ref)
    end)
  end

  defp beat(proxy, sync, opts, interval, ref) do
    receive do
      {:DOWN, ^ref, _, _, _} -> :ok
    after
      interval ->
        started = now()
        try do
          fresh_at = RouteSync.authority_time(opts)
          if Process.alive?(sync), do: GenServer.cast(proxy, {:heartbeat, min(started, fresh_at)})
        catch
          :exit, _ -> :ok
        end

        beat(proxy, sync, opts, interval, ref)
    end
  end

  @impl true
  def handle_cast({:heartbeat, fresh_at}, state) do
    if state.disabled,
      do: {:noreply, state},
      else: {:noreply, renew(state, fresh_at)}
  end

  @impl true
  def handle_call(:authority, _, state), do: {:reply, {self(), state.authority}, state}

  def handle_call({:renew, fresh_at}, _, state) do
    state = renew(%{state | disabled: false}, fresh_at)
    {:reply, if(valid?(state), do: :ok, else: :expired), state}
  end

  def handle_call(:expire, _, state), do: {:reply, :ok, expire(%{state | disabled: true})}
  def handle_call(:valid, _, state), do: {:reply, valid?(state), state}
  def handle_call(:count, _, state), do: {:reply, :ets.info(state.streams, :size), state}

  def handle_call({:grant, handle, grant}, _, state) do
    if valid?(state) do
      timer = Process.send_after(self(), {:discard, handle}, @handoff_ms)
      {:reply, :ok, put_in(state.grants[handle], {grant, timer, now() + @handoff_ms})}
    else
      {:reply, :expired, state}
    end
  end

  def handle_call({:take, handle}, _, state) do
    case Map.pop(state.grants, handle) do
      {nil, _} ->
        {:reply, nil, state}

      {{grant, timer, deadline}, grants} ->
        Process.cancel_timer(timer)
        {:reply, if(valid?(state) and now() < deadline, do: grant), %{state | grants: grants}}
    end
  end

  def handle_call({:open, route, principal}, from, state),
    do: handle_call({:open, route, principal, nil, nil}, from, state)

  # Revocations arrive in the same mailbox, so a lookup after one misses.
  # Revalidate current route/policy ownership before returning the handle.
  def handle_call({:charge_handle, handle}, _, state) do
    reply =
      with true <- valid?(state),
           [{_, id}] <- :ets.lookup(state.handles, handle),
           [{_, stream}] <- :ets.lookup(state.streams, id),
           true <- stream.expires_at_ms > wall_time(),
           true <- allowed?(stream.route, stream.principal, state.opts) do
        {:ok, %{principal: stream.principal, route: stream.route, stream_id: id}}
      else
        _ -> :error
      end

    {:reply, reply, state}
  end

  def handle_call({:open, route, principal, downstream, charge_handle}, {pid, _}, state) do
    # Capture the version before authorization so a concurrent reload cannot
    # mark a decision taken on the old snapshot as already rechecked.
    version = Policy.version(state.opts)

    cond do
      not valid?(state) ->
        {:reply, :expired, expire(state)}

      not allowed?(route, principal, state.opts) ->
        {:reply, :revoked, state}

      true ->
        id = Process.monitor(pid)
        expiry = DateTime.to_unix(principal.expires_at, :millisecond)

        stream = %{
          pid: pid,
          downstream: downstream,
          principal: principal,
          policy_version: version,
          charge_handle: charge_handle,
          route: route,
          route_id: route.route_id,
          route_epoch: route.route_epoch,
          activation_id: route.activation_id,
          runtime_ref: route[:runtime_ref],
          upstream_url: route.upstream_url,
          expires_at_ms: expiry,
          timer: expiry_timer(id, expiry)
        }

        :ets.insert(state.streams, {id, stream})
        if charge_handle, do: :ets.insert(state.handles, {charge_handle, id})
        {:reply, {:ok, id}, state}
    end
  end

  def handle_call({:close, id}, _, state) do
    remove(state, id)
    {:reply, :ok, state}
  end

  @impl true
  def handle_info({:DOWN, ref, _, _, _}, %{sync: ref} = state) do
    {:stop, :shutdown, expire(state)}
  end

  def handle_info({:DOWN, id, _, _, _}, state) do
    remove(state, id)

    case :ets.take(state.cuts, id) do
      [{_, reason, started}] ->
        :telemetry.execute(
          [:mesh, :stream_proxy, :revocation],
          %{count: 1, cut_ms: max(wall_time() - started, 0)},
          %{reason: reason, metrics_table: state.opts[:metrics_table]}
        )

      [] ->
        :ok
    end

    {:noreply, state}
  end

  def handle_info({:mesh_tombstone, deny}, state) do
    for {id, stream} <- :ets.tab2list(state.streams),
        stream.principal.tenant_id == deny.tenant_id,
        matches?(deny, stream) do
      kill(state, id, stream, deny[:reason] || deny.kind, deny[:emitted_at_ms] || wall_time())
    end

    {:noreply, state}
  end

  def handle_info({:policy_reload, started}, state) do
    recheck(state, started)
    {:noreply, state}
  end

  def handle_info({:mesh_route_update, _}, state) do
    recheck(state, wall_time())
    {:noreply, state}
  end

  def handle_info({:credential, id}, state) do
    if stream = :ets.lookup_element(state.streams, id, 2, nil) do
      if stream.expires_at_ms <= wall_time() do
        kill(state, id, stream, :expired, stream.expires_at_ms)
      else
        timer = expiry_timer(id, stream.expires_at_ms)
        :ets.insert(state.streams, {id, %{stream | timer: timer}})
      end
    end

    {:noreply, state}
  end

  def handle_info({:timeout, timer, :lease}, %{timer: timer} = state),
    do: {:noreply, expire(state)}

  def handle_info({:discard, handle}, state),
    do: {:noreply, %{state | grants: Map.delete(state.grants, handle)}}

  def handle_info(_, state), do: {:noreply, state}

  defp valid?(state), do: state.deadline != nil and now() < state.deadline

  defp renew(state, fresh_at) do
    deadline = fresh_at + state.ttl
    state = if state.deadline && not valid?(state), do: expire(state), else: state

    cond do
      deadline <= now() -> expire(state)
      state.deadline && deadline <= state.deadline -> state
      true ->
        if state.timer, do: Process.cancel_timer(state.timer)
        timer = :erlang.start_timer(max(0, deadline - now()), self(), :lease)
        %{state | deadline: deadline, timer: timer}
    end
  end

  defp expire(state) do
    if state.timer, do: Process.cancel_timer(state.timer)
    overdue = if state.deadline, do: max(now() - state.deadline, 0), else: 0
    started = wall_time() - overdue

    for {id, stream} <- :ets.tab2list(state.streams) do
      kill(state, id, stream, :lease_expired, started)
    end

    %{state | deadline: nil, timer: nil, grants: %{}}
  end

  defp matches?(%{kind: :tenant}, _), do: true
  defp matches?(%{kind: :route, route_id: id}, stream), do: stream.route_id == id
  defp matches?(%{kind: :principal, actor_uid: uid}, stream),
    do: Principal.actor_uid(stream.principal) == uid

  defp expiry_timer(id, expiry) do
    # Recheck long credentials against wall time even after a clock adjustment.
    Process.send_after(self(), {:credential, id}, min(60_000, max(0, expiry - wall_time())))
  end

  defp allowed?(route, principal, opts) do
    target = %{tenant_id: route.tenant_id, zone: route.owner_zone}

    not route.parked and RouteSync.http_url?(route.upstream_url) and
      current_grant?(route, opts) and
      not RouteSync.revoked?(route.tenant_id, route.route_id, Principal.actor_uid(principal), opts) and
      ExtAuthz.audience?(route, principal) and
      Policy.authorize(principal, target, :discover, opts) == :allow and
      Policy.authorize(principal, target, :route, opts) == :allow
  end

  defp current_grant?(route, opts) do
    case RouteSync.lookup_route(route.route_id, opts) do
      {:ok, current} -> RouteSync.same_grant?(route, current)
      _ -> false
    end
  end

  defp recheck(state, started) do
    version = Policy.version(state.opts)

    for {id, stream} <- :ets.tab2list(state.streams) do
      case RouteSync.lookup_route(stream.route_id, state.opts) do
        {:ok, route} ->
          cond do
            route.route_epoch != stream.route_epoch or route.activation_id != stream.activation_id or
                route[:runtime_ref] != stream.runtime_ref or
                route.upstream_url != stream.upstream_url ->
              kill(state, id, stream, :revoked, route[:updated_at_ms] || started)

            stream.expires_at_ms <= wall_time() ->
              kill(state, id, stream, :expired, stream.expires_at_ms)

            version == stream.policy_version ->
              :ok

            allowed?(route, stream.principal, state.opts) ->
              :ets.insert(state.streams, {id, %{stream | policy_version: version}})

            true ->
              kill(state, id, stream, :revoked, started)
          end

        _ ->
          kill(state, id, stream, :revoked, started)
      end
    end
  end

  defp kill(state, id, stream, reason, started) do
    # Only :kill interrupts blocked socket I/O. Observe DOWN before recording latency.
    :ets.insert(state.cuts, {id, reason, started})
    Process.cancel_timer(stream.timer)
    :ets.delete(state.streams, id)
    :ets.delete(state.handles, stream.charge_handle)
    Process.exit(stream.pid, :kill)
    reset_stream(stream.downstream)
  end

  defp remove(state, id) do
    case :ets.take(state.streams, id) do
      [{_, stream}] ->
        :ets.delete(state.handles, stream.charge_handle)
        Process.cancel_timer(stream.timer)
        Process.demonitor(id, [:flush])

      [] ->
        :ok
    end
  end

  def proxy_conn(conn, %{route: route, principal: principal} = decision, opts) do
    proxy = GenServer.whereis(server(opts))

    # sanitize_request/4 makes a new handle each time, so the handle of the grant
    # is a different one. Register the handle that the upstream receives.
    [handle] = Headers.values(decision.forwarded_headers, "x-mesh-charge-handle")

    case GenServer.call(proxy, {:open, route, principal, downstream(conn), handle}) do
      {:ok, id} ->
        monitor = Process.monitor(proxy)

        result =
          try do
            forward(conn, decision, monitor, opts)
          after
            Process.demonitor(monitor, [:flush])
            GenServer.call(proxy, {:close, id})
          end

        # Unregister before writing a complete response so a route update right
        # after the client reads it cannot kill a reused keep-alive handler.
        case result do
          {:respond, resp_conn, status, body} -> send_resp(resp_conn, status, body)
          resp_conn -> resp_conn
        end

      :expired ->
        send_resp(conn, 503, "lease expired")

      :revoked ->
        send_resp(conn, 404, "not found")
    end
  end

  defp forward(conn, %{route: route, forwarded_headers: headers}, monitor, opts) do
    uri = URI.parse(route.upstream_url)
    grpc = Mesh.Ingress.WakeGate.classify(conn.method, headers) == :grpc

    protocols =
      cond do
        websocket?(conn) -> [:http1]
        grpc or route[:upstream_protocol] == :http2 or route[:http2] == true -> [:http2]
        uri.scheme == "https" -> [:http2, :http1]
        true -> [:http1]
      end

    with scheme when scheme in [:http, :https] <-
           %{"http" => :http, "https" => :https}[uri.scheme],
         {:ok, target} <- target_header(route, opts),
         {:ok, tls} <- UpstreamTls.transport_opts(uri, ingress_option(opts, :upstream_tls)),
         connect_opts =
           [
             protocols: protocols,
             transport_opts: [timeout: 5_000] ++ tls
           ] ++ connect_hostname(route),
         {:ok, http} <- HTTP.connect(scheme, uri.host, uri.port, connect_opts) do
      try do
        path = String.trim_trailing(uri.path || "", "/") <> conn.request_path
        path = if conn.query_string == "", do: path, else: path <> "?" <> conn.query_string

        host = if HTTP.protocol(http) == :http1, do: host_header(route, conn, opts), else: []

        request_headers =
          Enum.reject(end_to_end(headers), fn {key, _} ->
            key = String.downcase(key, :ascii)
            key in ["host", "expect"] or List.keymember?(target, key, 0)
          end) ++ host ++ target

        request_headers =
          cond do
            websocket?(conn) -> upgrade_headers() ++ request_headers
            HTTP.protocol(http) == :http2 and (grpc or "trailers" in Headers.values(headers, "te")) ->
              [{"te", "trailers"} | request_headers]
            true -> request_headers
          end

        body =
          if conn.method in ~w(POST PUT PATCH DELETE) or
               get_req_header(conn, "content-length") != [] or
               get_req_header(conn, "transfer-encoding") != [],
             do: :stream

        # This is the only upstream handoff. No retry after any send/read error.
        case HTTP.request(http, conn.method, path, request_headers, body) do
          {:ok, http, ref} ->
            transfer = %{
              ref: ref,
              upload: body,
              pending: "",
              status: nil,
              route: route,
              monitor: monitor,
              opts: opts
            }

            relay(http, conn, transfer)

          _ ->
            {:respond, conn, 502, "upstream failed"}
        end
      after
        HTTP.close(http)
      end
    else
      _ -> {:respond, conn, 502, "upstream unavailable"}
    end
  end

  # Set Mint's HTTP/2 :authority to the canonical public route hostname so
  # upstream sandboxes see their own host rather than the internal router.
  # UpstreamTls pins TLS SNI separately to the router's own server_name/host.
  defp connect_hostname(%{hostname: host}) when is_binary(host) and host != "",
    do: [hostname: host]

  defp connect_hostname(_), do: []

  # Preserve the canonical public route hostname on HTTP/1.1 so upstream
  # verify same-origin writes (Origin vs Host) instead of seeing the internal
  # router service address. Never forward raw client Host bytes.
  defp host_header(%{hostname: host}, conn, opts) when is_binary(host) and host != "" do
    if ingress_option(opts, :local_dev_only) do
      case get_req_header(conn, "host") do
        [authority] ->
          case String.split(authority, ":", parts: 2) do
            [_, port_str] ->
              case Integer.parse(port_str) do
                {port, ""} when port in 1..65_535 ->
                  default = if conn.scheme == :https, do: 443, else: 80
                  if port == default, do: [{"host", host}], else: [{"host", "#{host}:#{port}"}]

                _ ->
                  [{"host", host}]
              end

            _ ->
              [{"host", host}]
          end

        _ ->
          [{"host", host}]
      end
    else
      [{"host", host}]
    end
  end

  defp host_header(_, _, _), do: []

  # A shared upstream router selects the actor by this header. Only the
  # runtime's own binding may supply it, so a route without one is refused.
  defp target_header(route, opts) do
    case {ingress_option(opts, :upstream_target_header), route[:runtime_ref]} do
      {nil, _} ->
        {:ok, []}

      {name, ref} when is_binary(ref) ->
        if Regex.match?(~r/\A[\x21-\x7e]+\z/, ref),
          do: {:ok, [{String.downcase(name, :ascii), ref}]},
          else: {:error, :invalid_runtime_ref}

      _ ->
        {:error, :missing_runtime_ref}
    end
  end

  defp ingress_option(opts, key) do
    Keyword.get_lazy(opts, key, fn -> opts[:config] && opts[:config].wedges.ingress[key] end)
  end

  # Bandit requires the stream owner to perform both reads and writes. Read
  # one HTTP/2 frame at a time, interleaving Mint events even before request
  # EOF. Never buffer more input while the upstream send window is closed.
  defp relay(http, conn, %{monitor: monitor} = transfer) do
    window =
      if transfer.upload,
        do: HTTP.request_body_window(http, transfer.ref),
        else: 0

    eof = transfer.upload == :eof and transfer.pending == ""
    wait = if window > 0 or eof, do: 0, else: :infinity

    receive do
      {:DOWN, ^monitor, _, _, _} ->
        abort(conn)

      {:bandit, {:rst_stream, _}} ->
        Process.exit(self(), :kill)

      message when Mint.HTTP.is_connection_message(http, message) ->
        case HTTP.stream(http, message) do
          {:ok, http, events} -> respond(events, http, conn, transfer)
          _ -> failed(conn)
        end
    after
      wait -> upload(http, conn, transfer, window)
    end
  end

  defp upload(http, conn, %{pending: "", upload: :stream} = transfer, window) do
    opts =
      if downstream(conn),
        do: [length: 0, read_timeout: 10],
        else: [length: 65_536]

    case read_body(conn, opts) do
      {status, bytes, conn} when status in [:ok, :more] ->
        # A short read may have consumed the last DATA frame while
        # exceeding the requested length. Send EOF even at a zero window.
        ended = match?({Bandit.Adapter, %{transport: %{state: :remote_closed}}}, conn.adapter)
        next = if status == :ok or ended, do: :eof, else: :stream
        transfer = %{transfer | upload: next, pending: bytes}

        if bytes == "" and next == :stream,
          do: relay(http, conn, transfer),
          else: upload(http, conn, transfer, window)

      _ ->
        failed(conn)
    end
  end

  defp upload(http, conn, %{pending: "", upload: :eof} = transfer, _) do
    send_part(http, conn, %{transfer | upload: nil}, :eof)
  end

  defp upload(http, conn, transfer, window) do
    size = min(window, byte_size(transfer.pending))
    <<part::binary-size(size), rest::binary>> = transfer.pending
    send_part(http, conn, %{transfer | pending: rest}, part)
  end

  defp send_part(http, conn, transfer, data) do
    case HTTP.stream_request_body(http, transfer.ref, data) do
      {:ok, http} -> relay(http, conn, transfer)
      _ -> failed(conn)
    end
  end

  defp respond([], http, conn, transfer), do: relay(http, conn, transfer)

  defp respond([event | rest], http, conn, %{ref: ref, status: status} = transfer) do
    case event do
      {:status, ^ref, code} ->
        respond(rest, http, conn, %{transfer | status: code})

      {:headers, ^ref, headers} when status == 101 ->
        upgrade(conn, http, headers, rest, transfer.monitor, transfer.opts)

      {:headers, ^ref, headers} when status >= 200 and conn.state == :unset ->
        headers = headers |> end_to_end() |> Headers.sanitize_response([])

        conn =
          conn
          |> prepend_resp_headers(headers)
          |> put_resp_header("content-security-policy", Browser.iframe_csp(transfer.route))
          |> disable_h2_compression()

        if conn.method == "HEAD" or status in [204, 304] do
          {:respond, conn, status, ""}
        else
          respond(rest, http, send_chunked(conn, status), transfer)
        end

      {:headers, ^ref, trailers} when conn.state == :chunked ->
        trailers = Enum.filter(trailers, fn {name, _} ->
          name in ["grpc-status", "grpc-message", "grpc-status-details-bin"]
        end)

        respond(rest, http, finish_trailers(conn, trailers), transfer)

      {:data, ^ref, data} ->
        case chunk(conn, data) do
          {:ok, conn} -> respond(rest, http, conn, transfer)
          {:error, _} -> conn
        end

      {:done, ^ref} ->
        conn

      {:error, ^ref, _} ->
        failed(conn)

      _ ->
        respond(rest, http, conn, transfer)
    end
  end

  defp failed(%{state: :unset} = conn), do: {:respond, conn, 502, "upstream failed"}
  defp failed(conn), do: abort(conn)

  defp abort(conn) do
    reset_stream(downstream(conn))
    Process.exit(self(), :kill)
  end

  # Plug 1.20 has no response trailer API. Use the same connection messages
  # as Bandit 1.12's HTTP/2 transport. A trailer block has no :status and
  # ends the stream, so Bandit must not append an empty DATA frame afterwards.
  defp downstream(%{adapter: {Bandit.Adapter, %{transport: %Bandit.HTTP2.Stream{} = stream}}}),
    do: {stream.connection_pid, stream.stream_id}

  defp downstream(_), do: nil

  defp reset_stream(nil), do: :ok
  defp reset_stream({pid, id}), do: send(pid, {{:send_rst_stream, 8}, id})

  defp disable_h2_compression(%{adapter: {Bandit.Adapter, adapter}} = conn) do
    if downstream(conn),
      do: %{conn | adapter: {Bandit.Adapter, %{adapter | content_encoding: nil}}},
      else: conn
  end

  defp disable_h2_compression(conn), do: conn

  defp finish_trailers(conn, []), do: conn

  defp finish_trailers(conn, trailers) do
    if target = downstream(conn) do
      {pid, id} = target
      {mod, adapter} = conn.adapter
      stream = adapter.transport
      state = if stream.state == :remote_closed, do: :closed, else: :local_closed
      send(pid, {{:send_headers, trailers, true}, id})
      %{conn | state: :sent, adapter: {mod, %{adapter | transport: %{stream | state: state}}}}
    else
      conn
    end
  end

  defp websocket?(conn) do
    Browser.websocket_upgrade?(conn.method, conn.req_headers) and
      Bandit.WebSocket.UpgradeValidation.validate_upgrade(conn) == :ok
  end

  defp upgrade_headers, do: [{"connection", "Upgrade"}, {"upgrade", "websocket"}]

  # Once both endpoints have switched protocols the payload is opaque.
  # Keep the Bandit handler registered and relay masked frames unchanged.
  defp upgrade(conn, http, headers, events, monitor, opts) do
    with true <- websocket?(conn),
         {Bandit.Adapter, %{transport: %Bandit.HTTP1.Socket{socket: client, buffer: buffered}}} <-
           conn.adapter,
         [key] <- get_req_header(conn, "sec-websocket-key"),
         accept =
           Base.encode64(:crypto.hash(:sha, key <> "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")),
         [^accept] <- Headers.values(headers, "sec-websocket-accept"),
         [protocol] <- Headers.values(headers, "upgrade"),
         "websocket" <- String.downcase(protocol, :ascii) do
      inform!(conn, 101, upgrade_headers() ++ Headers.sanitize_response(end_to_end(headers), []))
      Mesh.Metrics.request(:ingress, :proxy, 101, opts)
      upstream = HTTP.get_socket(http)
      transport = if is_port(upstream), do: :gen_tcp, else: :ssl
      initial = for {:data, _, bytes} <- events, do: bytes

      with :ok <- Socket.send(client, initial),
           :ok <- transport.send(upstream, buffered),
           :ok <- Socket.setopts(client, active: :once) do
        tunnel(client, upstream, transport, monitor)
      end

      # Neither socket can return to an HTTP connection pool after a 101.
      Process.exit(self(), :kill)
    else
      _ -> {:respond, conn, 502, "invalid upgrade"}
    end
  end

  defp tunnel(%{socket: downstream} = client, upstream, transport, monitor) do
    receive do
      {type, ^downstream, data} when type in [:tcp, :ssl] ->
        with :ok <- transport.send(upstream, data),
             :ok <- Socket.setopts(client, active: :once),
             do: tunnel(client, upstream, transport, monitor)

      {type, ^upstream, data} when type in [:tcp, :ssl] ->
        with :ok <- Socket.send(client, data),
             :ok <-
               if(transport == :ssl,
                 do: :ssl.setopts(upstream, active: :once),
                 else: :inet.setopts(upstream, active: :once)
               ),
             do: tunnel(client, upstream, transport, monitor)

      {:DOWN, ^monitor, _, _, _} ->
        :closed

      {type, _} when type in [:tcp_closed, :ssl_closed] ->
        :closed

      {type, _, _} when type in [:tcp_error, :ssl_error] ->
        :closed
    end
  end

  defp end_to_end(headers) do
    excluded =
      Headers.values(headers, "connection")
      |> Enum.flat_map(&String.split(&1, ","))
      |> Enum.map(&String.downcase(String.trim(&1), :ascii))

    Enum.reject(headers, fn {name, _} -> name in @hop or name in excluded end)
  end
end
