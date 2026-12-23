defmodule Mesh.StreamProxy do
  @moduledoc """
  Owns the lease and admission registry. Each Bandit request process owns
  exactly one Mint socket. Killing that process interrupts both directions,
  even while blocked reading an upload or writing to a slow client.
  """
  use GenServer
  import Plug.Conn
  alias Mesh.{Policy, Principal, RouteSync}
  alias Mesh.Ingress.{Browser, ExtAuthz, Headers}
  alias ThousandIsland.Socket
  alias Mint.HTTP
  require Mint.HTTP

  @hop ~w(connection keep-alive proxy-authenticate proxy-authorization te trailer transfer-encoding upgrade content-length)
  @handoff_ms 5_000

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

  defp authorized(_, :deny, response, _), do: {:deny, response}

  defp authorized(conn, route, principal, opts) do
    with [id] when id == route.route_id <- get_req_header(conn, "x-mesh-route-id"),
         {:ok, headers} <- Headers.sanitize_request(conn.req_headers, route, principal, opts) do
      {:ok, Map.merge(headers, %{route: route, principal: principal})}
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

  def handle_call({:open, route, principal}, {pid, _}, state) do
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
          principal: principal,
          policy_version: version,
          route_id: route.route_id,
          route_epoch: route.route_epoch,
          activation_id: route.activation_id,
          upstream_url: route.upstream_url,
          expires_at_ms: expiry,
          timer: expiry_timer(id, expiry)
        }

        :ets.insert(state.streams, {id, stream})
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
      RouteSync.lookup_route(route.route_id, opts) == {:ok, route} and
      not RouteSync.revoked?(route.tenant_id, route.route_id, Principal.actor_uid(principal), opts) and
      ExtAuthz.audience?(route, principal) and
      Policy.authorize(principal, target, :discover, opts) == :allow and
      Policy.authorize(principal, target, :route, opts) == :allow
  end

  defp recheck(state, started) do
    version = Policy.version(state.opts)

    for {id, stream} <- :ets.tab2list(state.streams) do
      case RouteSync.lookup_route(stream.route_id, state.opts) do
        {:ok, route} ->
          cond do
            route.route_epoch != stream.route_epoch or route.activation_id != stream.activation_id or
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
    Process.exit(stream.pid, :kill)
  end

  defp remove(state, id) do
    case :ets.take(state.streams, id) do
      [{_, stream}] ->
        Process.cancel_timer(stream.timer)
        Process.demonitor(id, [:flush])

      [] ->
        :ok
    end
  end

  def proxy_conn(conn, %{route: route, principal: principal} = decision, opts) do
    proxy = GenServer.whereis(server(opts))

    case GenServer.call(proxy, {:open, route, principal}) do
      {:ok, id} ->
        monitor = Process.monitor(proxy)

        try do
          forward(conn, decision, monitor, opts)
        after
          Process.demonitor(monitor, [:flush])
          GenServer.call(proxy, {:close, id})
        end

      :expired ->
        send_resp(conn, 503, "lease expired")

      :revoked ->
        send_resp(conn, 404, "not found")
    end
  end

  defp forward(conn, %{route: route, forwarded_headers: headers}, monitor, opts) do
    uri = URI.parse(route.upstream_url)

    with scheme when scheme in [:http, :https] <-
           %{"http" => :http, "https" => :https}[uri.scheme],
         {:ok, http} <-
           HTTP.connect(scheme, uri.host, uri.port,
             protocols: [:http1],
             transport_opts: [timeout: 5_000]
           ) do
      try do
        path = String.trim_trailing(uri.path || "", "/") <> conn.request_path
        path = if conn.query_string == "", do: path, else: path <> "?" <> conn.query_string

        request_headers =
          Enum.reject(end_to_end(headers), fn {key, _} -> key in ["host", "expect"] end)

        request_headers =
          if websocket?(conn), do: upgrade_headers() ++ request_headers, else: request_headers

        body =
          if conn.method in ~w(POST PUT PATCH DELETE) or
               get_req_header(conn, "content-length") != [] or
               get_req_header(conn, "transfer-encoding") != [],
             do: :stream

        # This is the only upstream handoff. No retry after any send/read error.
        with {:ok, http, ref} <- HTTP.request(http, conn.method, path, request_headers, body),
             {:ok, http, conn} <- upload(http, ref, conn, body) do
          receive_response(http, conn, nil, route, monitor, opts)
        else
          _ -> send_resp(conn, 502, "upstream failed")
        end
      after
        HTTP.close(http)
      end
    else
      _ -> send_resp(conn, 502, "upstream unavailable")
    end
  end

  defp upload(http, _, conn, nil), do: {:ok, http, conn}

  defp upload(http, ref, conn, :stream) do
    with {status, bytes, conn} when status in [:ok, :more] <- read_body(conn, length: 65_536),
         {:ok, http} <-
           if(bytes == "", do: {:ok, http}, else: HTTP.stream_request_body(http, ref, bytes)) do
      if status == :more do
        upload(http, ref, conn, :stream)
      else
        with {:ok, http} <- HTTP.stream_request_body(http, ref, :eof), do: {:ok, http, conn}
      end
    end
  end

  defp receive_response(http, conn, status, route, monitor, opts) do
    receive do
      {:DOWN, ^monitor, _, _, _} ->
        Process.exit(self(), :kill)

      message when Mint.HTTP.is_connection_message(http, message) ->
        case HTTP.stream(http, message) do
          {:ok, http, events} -> respond(events, http, conn, status, route, monitor, opts)
          _ when conn.state == :chunked -> Process.exit(self(), :kill)
          _ -> send_resp(conn, 502, "upstream failed")
        end
    end
  end

  defp respond([], http, conn, status, route, monitor, opts),
    do: receive_response(http, conn, status, route, monitor, opts)

  defp respond([event | rest], http, conn, status, route, monitor, opts) do
    case event do
      {:status, _, code} ->
        respond(rest, http, conn, code, route, monitor, opts)

      {:headers, _, headers} when status == 101 ->
        upgrade(conn, http, headers, rest, monitor, opts)

      {:headers, _, headers} when status >= 200 and conn.state == :unset ->
        headers = headers |> end_to_end() |> Headers.sanitize_response([])

        conn =
          conn
          |> prepend_resp_headers(headers)
          |> put_resp_header("content-security-policy", Mesh.Ingress.Browser.iframe_csp(route))

        conn =
          if conn.method == "HEAD" or status in [204, 304],
            do: send_resp(conn, status, ""),
            else: send_chunked(conn, status)

        respond(rest, http, conn, status, route, monitor, opts)

      {:data, _, data} ->
        case chunk(conn, data) do
          {:ok, conn} -> respond(rest, http, conn, status, route, monitor, opts)
          {:error, _} -> conn
        end

      {:done, _} ->
        conn

      _ ->
        respond(rest, http, conn, status, route, monitor, opts)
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
      _ -> send_resp(conn, 502, "invalid upgrade")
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
