defmodule Mesh.StreamProxy do
  @moduledoc """
  Owns the lease and admission registry. Each Bandit request process owns
  exactly one Mint socket. Killing that process interrupts both directions,
  even while blocked reading an upload or writing to a slow client.
  """
  use GenServer
  import Plug.Conn
  alias Mesh.{Principal, RouteSync}
  alias Mesh.Ingress.{Browser, Headers}
  alias ThousandIsland.Socket
  alias Mint.HTTP
  require Mint.HTTP

  @hop ~w(connection keep-alive proxy-authenticate proxy-authorization te trailer transfer-encoding upgrade content-length)
  @handoff_ms 5_000

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  def renew_lease(server \\ __MODULE__), do: GenServer.call(server, :renew)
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

  @impl true
  def init(opts) do
    opts =
      Keyword.merge(opts,
        route_sync: opts[:route_sync] || RouteSync,
        route_table: opts[:route_table] || :mesh_route_sync
      )

    sync = GenServer.whereis(opts[:route_sync])
    ref = Process.monitor(sync)
    :ok = RouteSync.subscribe(self(), opts)
    ttl = opts[:lease_ttl_ms] || 20_000

    state = %{
      streams: :ets.new(:active_streams, [:private]),
      grants: %{},
      sync: ref,
      ttl: ttl,
      deadline: nil,
      timer: nil,
      opts: opts
    }

    if opts[:auto_renew], do: heartbeat(self(), sync, opts, ttl)
    {:ok, renew(state)}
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
        :ok = RouteSync.subscribe(proxy, opts)
        if Process.alive?(sync), do: GenServer.cast(proxy, {:heartbeat, started})
        beat(proxy, sync, opts, interval, ref)
    end
  catch
    :exit, _ -> :ok
  end

  @impl true
  def handle_cast({:heartbeat, started}, state) do
    if valid?(state) and started + state.ttl > now(),
      do: {:noreply, renew(state)},
      else: {:noreply, state}
  end

  @impl true
  def handle_call(:renew, _, state), do: {:reply, :ok, renew(state)}
  def handle_call(:expire, _, state), do: {:reply, :ok, expire(state)}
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
        {:reply, if(now() < deadline, do: grant), %{state | grants: grants}}
    end
  end

  def handle_call({:open, route, uid}, {pid, _}, state) do
    # Close the race between authorization and registration. A tombstone
    # after this read is queued behind this call and sees the new stream.
    cond do
      not valid?(state) ->
        {:reply, :expired, expire(state)}

      RouteSync.revoked?(route.tenant_id, route.route_id, uid, state.opts) or
          RouteSync.lookup_route(route.route_id, state.opts) != {:ok, route} ->
        {:reply, :revoked, state}

      true ->
        id = Process.monitor(pid)
        :ets.insert(state.streams, {id, pid, route.tenant_id, route.route_id, uid})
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
    :ets.delete(state.streams, id)
    {:noreply, state}
  end

  def handle_info({:mesh_tombstone, deny}, state) do
    cut(
      state,
      fn tenant, route, uid ->
        tenant == deny.tenant_id and
          case deny.kind do
            :tenant -> true
            :route -> route == deny.route_id
            :principal -> uid == deny.actor_uid
          end
      end,
      deny.kind
    )

    {:noreply, state}
  end

  def handle_info({:timeout, timer, :lease}, %{timer: timer} = state),
    do: {:noreply, expire(state)}

  def handle_info({:discard, handle}, state),
    do: {:noreply, %{state | grants: Map.delete(state.grants, handle)}}

  def handle_info(_, state), do: {:noreply, state}

  defp valid?(state), do: state.deadline != nil and now() < state.deadline

  defp renew(state) do
    if state.timer, do: Process.cancel_timer(state.timer)
    if state.deadline && not valid?(state), do: cut(state, fn _, _, _ -> true end, :lease_expired)
    %{state | deadline: now() + state.ttl, timer: :erlang.start_timer(state.ttl, self(), :lease)}
  end

  defp expire(state) do
    if state.timer, do: Process.cancel_timer(state.timer)
    cut(state, fn _, _, _ -> true end, :lease_expired)
    %{state | deadline: nil, timer: nil, grants: %{}}
  end

  defp cut(state, match?, reason) do
    started = now()

    count =
      Enum.reduce(:ets.tab2list(state.streams), 0, fn {id, pid, tenant, route, uid}, acc ->
        if match?.(tenant, route, uid) do
          # Thousand Island traps exits. Only :kill interrupts blocked socket I/O.
          Process.exit(pid, :kill)
          remove(state, id)
          acc + 1
        else
          acc
        end
      end)

    if count > 0 do
      :telemetry.execute(
        [:mesh, :stream_proxy, :revocation],
        %{count: count, cut_ms: max(now() - started, 0)},
        %{reason: reason, metrics_table: state.opts[:metrics_table]}
      )
    end
  end

  defp remove(state, id) do
    Process.demonitor(id, [:flush])
    :ets.delete(state.streams, id)
  end

  def proxy_conn(conn, %{route: route, principal: principal} = decision, opts) do
    proxy = GenServer.whereis(server(opts))

    case GenServer.call(proxy, {:open, route, Principal.actor_uid(principal)}) do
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
