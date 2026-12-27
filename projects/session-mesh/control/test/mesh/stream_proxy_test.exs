defmodule Mesh.StreamProxyTest do
  use ExUnit.Case, async: true
  alias Mesh.{Adapter.Stub, Config, DevIngress, RouteSync, StreamProxy, TestSupport}
  alias Mesh.Ingress.{Hostname, Login}

  @target "x-target-actor"
  @router "router.example.test"
  @p384 [key: {:namedCurve, :secp384r1}, digest: :sha384]

  setup tags do
    ingress = %{
      enabled: true,
      local_dev_only: true,
      lease_ttl_ms: tags[:lease_ttl_ms] || 20_000
    }

    ingress =
      if tags[:mtls],
        do:
          Map.merge(ingress, %{
            upstream_target_header: @target,
            upstream_tls: tls_config(tags.mtls, tags.tmp_dir)
          }),
        else: ingress

    {:ok, config} = Config.validate(%{wedges: %{ingress: ingress}})

    opts =
      Mesh.Supervisor.names(__MODULE__) ++
        [config: config, initial_policy: TestSupport.policy(), port: 0, proxy_port: 0]

    sup = start_supervised!({Mesh.Supervisor, opts})
    start_supervised!({Finch, name: __MODULE__.Client})

    upstream =
      start_supervised!(
        {Bandit, plug: DevIngress.Sandbox, ip: {127, 0, 0, 1}, port: 0, startup_log: false}
      )

    for token <- ~w(a b),
        do: Stub.put_token(opts[:stub], token, TestSupport.principal(token, "client"))

    {:ok, route} =
      RouteSync.put_route(
        %{
          route_id: Hostname.mint_route_id(),
          shard: "dev",
          tenant_id: "t",
          owner_actor_id: "app",
          owner_actor_uid: "uid-app",
          owner_zone: "reviewer",
          activation_id: "first",
          upstream_url: url(upstream),
          interstitial_enabled: false
        },
        opts
      )

    children = Supervisor.which_children(sup)
    {_, control, _, _} = Enum.find(children, &match?({{Bandit, _}, _, _, _}, &1))
    {_, proxy, _, _} = List.keyfind(children, :mesh_stream_proxy, 0)
    %{
      opts: opts,
      server: opts[:stream_proxy],
      route: route,
      url: url(control),
      proxy: url(proxy),
      listener: proxy
    }
  end

  defp url(listener) do
    {:ok, {_, port}} = ThousandIsland.listener_info(listener)
    "http://127.0.0.1:#{port}"
  end

  defp headers(ctx, token \\ "a"),
    do: [{"host", ctx.route.hostname}, {"x-mesh-authorization", "Bearer " <> token}]

  defp events(ctx, token \\ "a") do
    ref =
      Finch.build(:get, ctx.url <> "/events", headers(ctx, token))
      |> Finch.async_request(__MODULE__.Client)

    assert_receive {^ref, {:status, 200}}, 2_000
    assert_receive {^ref, {:data, "data: alive" <> _}}, 2_000
    ref
  end

  defmodule GrpcEcho do
    import Plug.Conn

    def init(opts), do: opts

    def call(conn, observer) do
      send(observer, {:upstream, get_http_protocol(conn), get_req_header(conn, "te")})

      conn
      |> put_resp_header("content-type", "application/grpc")
      |> send_chunked(200)
      |> echo()
    end

    defp echo(conn) do
      case read_body(conn, length: 0) do
        {:more, data, conn} ->
          {:ok, conn} = chunk(conn, data)
          echo(conn)

        {:ok, "", conn} ->
          {mod, adapter} = conn.adapter
          stream = adapter.transport
          trailers = [{"grpc-status", "0"}, {"grpc-message", "complete"}]
          send(stream.connection_pid, {{:send_headers, trailers, true}, stream.stream_id})
          %{conn | state: :sent, adapter: {mod, %{adapter | transport: %{stream | state: :closed}}}}
      end
    end
  end

  defp grpc(ctx) do
    listener =
      start_supervised!(
        {Bandit, plug: {GrpcEcho, self()}, ip: {127, 0, 0, 1}, port: 0, startup_log: false},
        id: :grpc
      )

    {:ok, _} = RouteSync.put_route(%{ctx.route | route_epoch: 2, upstream_url: url(listener)}, ctx.opts)
    {:ok, http} =
      Mint.HTTP.connect(:http, "127.0.0.1", URI.parse(ctx.url).port,
        hostname: ctx.route.hostname, protocols: [:http2], mode: :passive
      )

    headers = [
      {"content-type", "application/grpc+proto"},
      {"te", "trailers"},
      {"x-mesh-authorization", "Bearer a"}
    ]

    {:ok, http, ref} = Mint.HTTP.request(http, "POST", "/echo.Service/Call", headers, :stream)
    {http, ref}
  end

  defp receive_until(http, predicate, events \\ []) do
    if Enum.any?(events, predicate) do
      {http, events}
    else
      assert {:ok, http, more} = Mint.HTTP.recv(http, 0, 2_000)
      receive_until(http, predicate, events ++ more)
    end
  end

  test "an HTTP/2 client reaches a cleartext HTTP/1.1-only backend", ctx do
    {:ok, listener} = :gen_tcp.listen(0, [:binary, active: false, ip: {127, 0, 0, 1}])
    {:ok, port} = :inet.port(listener)
    route = %{ctx.route | route_epoch: 2, upstream_url: "http://127.0.0.1:#{port}"}
    {:ok, _} = RouteSync.put_route(route, ctx.opts)

    {:ok, http} =
      Mint.HTTP.connect(:http, "127.0.0.1", URI.parse(ctx.url).port,
        hostname: route.hostname, protocols: [:http2], mode: :passive
      )

    {:ok, http, ref} =
      Mint.HTTP.request(http, "GET", "/web", [{"x-mesh-authorization", "Bearer a"}], nil)

    {:ok, socket} = :gen_tcp.accept(listener, 2_000)
    :ok = :inet.setopts(socket, packet: :line)
    assert {:ok, "GET /web HTTP/1.1\r\n"} = :gen_tcp.recv(socket, 0, 2_000)
    :ok = :gen_tcp.send(socket, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
    {http, events} = receive_until(http, &(&1 == {:done, ref}))
    assert {:status, ref, 200} in events
    assert {:data, ref, "ok"} in events
    Mint.HTTP.close(http)
    :gen_tcp.close(socket)
    :gen_tcp.close(listener)
  end

  test "HTTP/2 gRPC unary relays framed bytes and trailing status", ctx do
    {http, ref} = grpc(ctx)
    frame = <<0, 3::32, 10, 1, 65>>
    {:ok, http} = Mint.HTTP.stream_request_body(http, ref, frame)
    {:ok, http} = Mint.HTTP.stream_request_body(http, ref, :eof)
    {http, events} = receive_until(http, &(&1 == {:done, ref}))
    assert_receive {:upstream, :"HTTP/2", ["trailers"]}
    assert {:status, ref, 200} in events
    assert {:data, ref, frame} in events
    assert [{:headers, ^ref, trailers}, {:done, ^ref}] = Enum.take(events, -2)
    assert {"grpc-status", "0"} in trailers
    assert {"grpc-message", "complete"} in trailers
    Mint.HTTP.close(http)
  end

  defmodule Heartbeat do
    import Plug.Conn

    def init(opts), do: opts

    def call(conn, _) do
      {:ok, _, conn} = read_body(conn)
      conn |> put_resp_header("content-type", "application/grpc") |> send_chunked(200) |> beat()
    end

    defp beat(conn) do
      with {:ok, conn} <- chunk(conn, "beat") do
        Process.sleep(50)
        beat(conn)
      end
    end
  end

  # Opens a server stream on a listener with the options of the proxy. The
  # client sends END_STREAM with its message and then sends no more data.
  defp half_closed(ctx, read_timeout) do
    upstream =
      start_supervised!(
        {Bandit, plug: Heartbeat, ip: {127, 0, 0, 1}, port: 0, startup_log: false},
        id: :heartbeat
      )

    {:ok, _} = RouteSync.put_route(%{ctx.route | route_epoch: 2, upstream_url: url(upstream)}, ctx.opts)

    proxy =
      start_supervised!(
        {Bandit,
         plug: {Mesh.Router, Keyword.put(ctx.opts, :proxy_only, true)},
         ip: {127, 0, 0, 1},
         port: 0,
         thousand_island_options: [read_timeout: read_timeout],
         startup_log: false},
        id: :short_proxy
      )

    type = {"content-type", "application/grpc"}

    check =
      Finch.build(:post, ctx.url <> "/.mesh/ext_authz/bench.Echo/Watch", [type | headers(ctx)], "")
      |> Finch.request!(__MODULE__.Client)

    assert check.status == 200
    selectors = Enum.filter(check.headers, &String.starts_with?(elem(&1, 0), "x-mesh-"))

    {:ok, http} =
      Mint.HTTP.connect(:http, "127.0.0.1", URI.parse(url(proxy)).port,
        hostname: ctx.route.hostname, protocols: [:http2], mode: :passive
      )

    {:ok, http, ref} =
      Mint.HTTP.request(http, "POST", "/bench.Echo/Watch", [type, {"te", "trailers"} | selectors], "ask")

    {http, ref}
  end

  # Mint answers SETTINGS by itself, but it sends no DATA and no WINDOW_UPDATE
  # for these few bytes. Thus the server receives nothing after the request.
  defp beats(http, ref, until, count \\ 0) do
    if System.monotonic_time(:millisecond) >= until do
      {:alive, count}
    else
      case Mint.HTTP.recv(http, 0, 1_000) do
        {:ok, http, events} ->
          if Enum.any?(events, &match?({:error, ^ref, _}, &1)),
            do: {:reset, count},
            else: beats(http, ref, until, count + Enum.count(events, &match?({:data, ^ref, _}, &1)))

        {:error, _, _, _} ->
          {:reset, count}
      end
    end
  end

  test "a read timeout resets a half-closed HTTP/2 stream that still sends data", ctx do
    {http, ref} = half_closed(ctx, 300)
    assert {:reset, count} = beats(http, ref, System.monotonic_time(:millisecond) + 3_000)
    assert count > 0
  end

  test "half-closed HTTP/2 streams stay open on the proxy listener", ctx do
    {http, ref} = half_closed(ctx, :infinity)
    assert {:alive, count} = beats(http, ref, System.monotonic_time(:millisecond) + 1_500)
    assert count > 5

    # The listener of the release uses the same setting, so no timer can run.
    {:ok, idle} =
      Mint.HTTP.connect(:http, "127.0.0.1", URI.parse(ctx.proxy).port, protocols: [:http2])

    {:ok, [handler]} = await_connections(ctx.listener)
    {socket, _} = :sys.get_state(handler)
    assert socket.read_timeout == :infinity
    Mint.HTTP.close(idle)
  end

  defp await_connections(listener, attempts \\ 100) do
    case ThousandIsland.connection_pids(listener) do
      {:ok, []} when attempts > 0 ->
        Process.sleep(10)
        await_connections(listener, attempts - 1)

      result ->
        result
    end
  end

  test "bidirectional gRPC returns each message before upload EOF and resets on revoke", ctx do
    {http, ref} = grpc(ctx)

    http =
      Enum.reduce([65, 66], http, fn n, http ->
        frame = <<0, 3::32, 10, 1, n>>
        {:ok, http} = Mint.HTTP.stream_request_body(http, ref, frame)
        {http, events} = receive_until(http, &(&1 == {:data, ref, frame}))
        refute {:done, ref} in events
        http
      end)

    assert_receive {:upstream, :"HTTP/2", ["trailers"]}
    assert StreamProxy.active_stream_count(ctx.server) == 1
    {:ok, _} = RouteSync.revoke_route("t", ctx.route.route_id, ctx.opts)
    {http, events} = receive_until(http, &match?({:error, ^ref, _}, &1))
    assert {:error, ^ref, %{reason: {:server_closed_request, :cancel}}} = List.last(events)
    assert StreamProxy.active_stream_count(ctx.server) == 0
    Mint.HTTP.close(http)
  end

  test "streams a large upload once and strips reserved cookies in both directions", ctx do
    body = String.duplicate("abc", 50_000)
    headers = headers(ctx) ++ [{"cookie", "app=ok"}, {"x-mesh-forged", "caller"}]

    result =
      Finch.build(:post, ctx.url <> "/echo?q=1", headers, body)
      |> Finch.request!(__MODULE__.Client)

    assert result.status == 200
    assert {"x-robots-tag", "noindex"} in result.headers

    assert [{"set-cookie", "app=saved; Path=/"}] ==
             Enum.filter(result.headers, &(elem(&1, 0) == "set-cookie"))

    assert %{"headers" => upstream, "method" => "POST", "query" => "q=1", "body" => ^body} =
             Jason.decode!(result.body)

    assert upstream["cookie"] == "app=ok"
    refute upstream["x-mesh-authorization"]
    refute upstream["x-mesh-forged"]
  end

  test "there is no POST replay after the upstream reads the body and disconnects", ctx do
    {:ok, listener} = :gen_tcp.listen(0, [:binary, active: false, ip: {127, 0, 0, 1}])
    {:ok, port} = :inet.port(listener)

    {:ok, _} =
      RouteSync.put_route(
        %{ctx.route | route_epoch: 2, upstream_url: "http://127.0.0.1:#{port}"},
        ctx.opts
      )

    client =
      Task.async(fn ->
        Finch.build(:post, ctx.url <> "/write", headers(ctx), "write-once")
        |> Finch.request!(__MODULE__.Client)
      end)

    {:ok, socket} = :gen_tcp.accept(listener, 2_000)
    assert read_request(socket, "") =~ "write-once"
    :gen_tcp.close(socket)
    assert Task.await(client).status == 502
    assert {:error, :timeout} = :gen_tcp.accept(listener, 50)
    :gen_tcp.close(listener)
  end

  defp read_request(socket, data) do
    if String.contains?(data, "write-once") do
      data
    else
      {:ok, bytes} = :gen_tcp.recv(socket, 0, 2_000)
      read_request(socket, data <> bytes)
    end
  end

  # Records what a shared mTLS router receives, then answers like the sandbox.
  defmodule Router do
    import Plug.Conn

    def init(opts), do: opts

    def call(conn, {observer, header}) do
      send(observer, {:routed, get_http_protocol(conn), get_req_header(conn, header), conn.host})
      DevIngress.Sandbox.call(conn, [])
    end
  end

  defp tls_config(mode, dir) do
    files = %{
      ca_file: Path.join(dir, "trust-bundle.pem"),
      cert_file: Path.join(dir, "credential-bundle.pem"),
      server_name: @router
    }

    if mode == :separate,
      do: %{files | cert_file: Path.join(dir, "tls.crt")} |> Map.put(:key_file, Path.join(dir, "tls.key")),
      else: files
  end

  defp issue(root, name, key \\ @p384) do
    san = {:Extension, {2, 5, 29, 17}, false, [dNSName: String.to_charlist(name)]}
    leaf = :public_key.pkix_test_data(%{root: root, peer: [extensions: [san]] ++ key})
    {type, der} = leaf[:key]
    # Kubernetes writes PKCS#8 keys.
    {:PrivateKeyInfo, _, _} =
      pkcs8 = :public_key.pem_entry_encode(:PrivateKeyInfo, :public_key.der_decode(type, der))

    %{cert: {:Certificate, leaf[:cert], :not_encrypted}, key: {type, der, :not_encrypted}, pkcs8: pkcs8}
  end

  defp write_pem(ctx, name, entries),
    do: File.write!(Path.join(ctx.tmp_dir, name), :public_key.pem_encode(entries))

  defp ca(root), do: {:Certificate, root.cert, :not_encrypted}

  defp router(ctx, options \\ []) do
    root = :public_key.pkix_test_root_cert(~c"Mesh Test CA", @p384)
    server = issue(root, options[:server_name] || @router)
    client = issue(root, "mesh.example.test")
    {type, der, _} = server.key

    transport = [
      cert: elem(server.cert, 1),
      key: {type, der},
      cacerts: [root.cert],
      verify: :verify_peer,
      fail_if_no_peer_cert: true,
      log_level: :none
    ]

    listener =
      start_supervised!(
        {Bandit,
         plug: {Router, {self(), @target}},
         scheme: :https,
         ip: {127, 0, 0, 1},
         port: 0,
         startup_log: false,
         http_2_options: [enabled: options[:http2] != false],
         thousand_island_options: [transport_options: transport]},
        id: :router
      )

    write_pem(ctx, "trust-bundle.pem", [ca(root)])
    write_pem(ctx, "credential-bundle.pem", [client.pkcs8, client.cert])
    write_pem(ctx, "tls.crt", [client.cert])
    write_pem(ctx, "tls.key", [client.key])
    {:ok, {_, port}} = ThousandIsland.listener_info(listener)

    route =
      Map.merge(ctx.route, %{
        route_epoch: 2,
        runtime_ref: "space/app",
        upstream_url: "https://127.0.0.1:#{port}"
      })

    {:ok, route} = RouteSync.put_route(route, ctx.opts)
    %{root: root, client: client, route: route}
  end

  defp get_status(ctx, extra \\ []) do
    Finch.build(:get, ctx.url <> "/echo", headers(ctx) ++ extra)
    |> Finch.request!(__MODULE__.Client)
    |> Map.fetch!(:status)
  end

  for {http2, protocol} <- [{true, :"HTTP/2"}, {false, :"HTTP/1.1"}] do
    @tag :tmp_dir
    @tag mtls: :combined, http2: http2, protocol: protocol
    test "mTLS over #{protocol} replaces a spoofed target with the runtime binding", ctx do
      router(ctx, http2: ctx.http2)
      protocol = ctx.protocol

      hostname = ctx.route.hostname

      for spoof <- [
            [],
            [{@target, "other/victim"}],
            [{"X-Target-Actor", "other/victim"}, {@target, "other/second"}],
            [{@target, "other/victim"}, {"connection", @target}]
          ] do
        assert get_status(ctx, spoof) == 200
        assert_receive {:routed, ^protocol, ["space/app"], ^hostname}
      end
    end
  end

  @tag :tmp_dir
  @tag mtls: :separate
  test "mTLS accepts a separate certificate and SEC1 key file", ctx do
    router(ctx)
    assert get_status(ctx) == 200
    assert_receive {:routed, _, ["space/app"], _}
  end

  @tag :tmp_dir
  @tag mtls: :combined
  test "each connect reads the rotated bundle, whatever its key type", ctx do
    %{root: root} = router(ctx)

    for key <- [
          [key: {:rsa, 2048, 65_537}, digest: :sha256],
          [key: {:namedCurve, :ed25519}, digest: :sha384],
          @p384
        ] do
      client = issue(root, "mesh.example.test", key)
      write_pem(ctx, "credential-bundle.pem", [client.cert, client.pkcs8])
      assert get_status(ctx) == 200
      assert_receive {:routed, _, ["space/app"], _}
    end
  end

  @tag :tmp_dir
  @tag mtls: :combined
  test "mTLS fails closed on missing, malformed or untrusted files and recovers", ctx do
    %{root: root, client: client} = router(ctx)
    other = :public_key.pkix_test_root_cert(~c"Other CA", @p384)
    stranger = issue(other, "mesh.example.test")
    broken = {:Certificate, "not a certificate", :not_encrypted}
    valid = %{"trust-bundle.pem" => [ca(root)], "credential-bundle.pem" => [client.pkcs8, client.cert]}

    for {file, content} <- [
          {"trust-bundle.pem", nil},
          {"trust-bundle.pem", []},
          {"trust-bundle.pem", [broken]},
          {"trust-bundle.pem", [ca(other)]},
          {"credential-bundle.pem", nil},
          {"credential-bundle.pem", []},
          {"credential-bundle.pem", [client.cert]},
          {"credential-bundle.pem", [client.pkcs8]},
          {"credential-bundle.pem", [client.pkcs8, broken]},
          {"credential-bundle.pem", [client.pkcs8, stranger.pkcs8, client.cert]},
          {"credential-bundle.pem", [stranger.pkcs8, stranger.cert]}
        ] do
      if content,
        do: write_pem(ctx, file, content),
        else: File.rm!(Path.join(ctx.tmp_dir, file))

      assert {file, content, get_status(ctx)} == {file, content, 502}
      refute_received {:routed, _, _, _}
      write_pem(ctx, file, valid[file])
    end

    assert get_status(ctx) == 200
  end

  @tag :tmp_dir
  @tag mtls: :combined
  test "mTLS refuses a server certificate for another name", ctx do
    router(ctx, server_name: "other.example.test")
    assert get_status(ctx) == 502
    refute_received {:routed, _, _}
  end

  @tag :tmp_dir
  @tag mtls: :combined
  test "a route without a usable runtime binding never reaches the router", ctx do
    %{route: route} = router(ctx)

    for {ref, epoch} <- Enum.with_index([nil, "", "a\r\nx-evil: 1", "a\nb", "a\0b", "a b", 7], 3) do
      {:ok, _} = RouteSync.put_route(%{route | runtime_ref: ref, route_epoch: epoch}, ctx.opts)
      assert {ref, get_status(ctx, [{@target, "other/victim"}])} == {ref, 502}
      refute_received {:routed, _, _, _}
    end
  end

  @tag :tmp_dir
  @tag mtls: :combined
  test "route updates right after a 502 never kill a reused keep-alive socket", ctx do
    %{route: route} = router(ctx)
    client = Module.concat(__MODULE__, KeepAliveClient)
    start_supervised!({Finch, name: client, pools: %{default: [size: 1, count: 1]}})

    for epoch <- 3..32 do
      {:ok, _} = RouteSync.put_route(%{route | runtime_ref: nil, route_epoch: epoch}, ctx.opts)

      assert Finch.build(:get, ctx.url <> "/echo", headers(ctx))
             |> Finch.request!(client)
             |> Map.fetch!(:status) == 502
    end
  end

  @tag :tmp_dir
  @tag mtls: :combined
  test "a WebSocket upgrade crosses mTLS with the runtime target", ctx do
    router(ctx)

    {:ok, socket} =
      :gen_tcp.connect({127, 0, 0, 1}, URI.parse(ctx.url).port, [
        :binary,
        active: false,
        packet: :line
      ])

    :ok =
      :gen_tcp.send(socket, [
        "GET /ws HTTP/1.1\r\nHost: #{ctx.route.hostname}\r\nX-Mesh-Authorization: Bearer a\r\n",
        "X-Target-Actor: other/victim\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n",
        "Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n"
      ])

    assert {:ok, "HTTP/1.1 101" <> _} = :gen_tcp.recv(socket, 0, 5_000)
    hostname = ctx.route.hostname
    assert_receive {:routed, :"HTTP/1.1", ["space/app"], ^hostname}
    skip_headers(socket)
    :ok = :inet.setopts(socket, packet: :raw)
    # A masked text frame carrying "ok".
    :ok = :gen_tcp.send(socket, <<129, 130, 1, 2, 3, 4, 110, 105>>)
    assert {:ok, <<129, 2, "ok">>} = :gen_tcp.recv(socket, 4, 2_000)
    :ok = StreamProxy.expire_lease(ctx.server)
    assert {:error, :closed} = :gen_tcp.recv(socket, 0, 2_000)
  end

  defp skip_headers(socket) do
    case :gen_tcp.recv(socket, 0, 2_000) do
      {:ok, "\r\n"} -> :ok
      {:ok, _} -> skip_headers(socket)
    end
  end

  test "a caller's own headers pass unchanged when no target header is configured", ctx do
    result =
      Finch.build(:get, ctx.url <> "/echo", headers(ctx) ++ [{@target, "caller"}])
      |> Finch.request!(__MODULE__.Client)

    assert Jason.decode!(result.body)["headers"][@target] == "caller"
  end

  test "principal denial only cuts its own viewer, tenant denial cuts the rest", ctx do
    a = events(ctx)
    b = events(ctx, "b")
    assert StreamProxy.active_stream_count(ctx.server) == 2
    {:ok, _} = RouteSync.revoke_principal("t", "uid-a", ctx.opts)
    assert_receive {^a, {:error, _}}, 1_000
    assert StreamProxy.active_stream_count(ctx.server) == 1
    assert_receive {^b, {:data, _}}, 1_000
    {:ok, _} = RouteSync.kill_tenant("t", ctx.opts)
    assert_receive {^b, {:error, _}}, 1_000
    assert StreamProxy.active_stream_count(ctx.server) == 0
  end

  defp registered(ctx) do
    registry = :ets.lookup_element(ctx.server, :registry, 2)
    rows = for table <- [:streams, :routes, :handles], do: :ets.info(registry[table], :size)
    {rows, map_size(:sys.get_state(ctx.server).watched)}
  end

  test "a request does not wait for a busy proxy, and the proxy still cuts it", ctx do
    :ok = :sys.suspend(ctx.server)
    request = Finch.build(:get, ctx.url <> "/echo", headers(ctx))
    assert Finch.request!(request, __MODULE__.Client).status == 200
    ref = events(ctx)
    {:ok, _} = RouteSync.revoke_route("t", ctx.route.route_id, ctx.opts)
    # Nothing new opens after the denial, also while the proxy did not read it.
    assert Finch.request!(request, __MODULE__.Client).status == 404
    :ok = :sys.resume(ctx.server)
    assert_receive {^ref, {:error, _}}, 1_000
    # A recheck that waited in the mailbox can come first, so any reason is right.
    assert_metric(ctx.opts, "session_mesh_revocation_cut_ms_count 1", 100)
    assert registered(ctx) == {[0, 0, 0], 0}
  end

  test "requests, refusals and cuts leave nothing in the registry", ctx do
    decision = fn route ->
      headers = [{"x-mesh-charge-handle", "handle-#{System.unique_integer()}"}]
      %{route: route, principal: TestSupport.principal("a", "client"), forwarded_headers: headers}
    end

    open = fn route ->
      Plug.Test.conn(:get, "http://#{route.hostname}/echo")
      |> StreamProxy.proxy_conn(decision.(route), ctx.opts)
      |> Map.fetch!(:status)
    end

    assert open.(ctx.route) == 200
    assert open.(%{ctx.route | activation_id: "other"}) == 404
    ref = events(ctx)
    assert {[1, 1, 1], 1} = registered(ctx)
    :ok = StreamProxy.expire_lease(ctx.server)
    assert_receive {^ref, {:error, _}}, 1_000
    assert open.(ctx.route) == 503
    assert registered(ctx) == {[0, 0, 0], 0}
  end

  test "route and policy changes during many requests leave no stale stream", ctx do
    client = Module.concat(__MODULE__, ChurnClient)
    start_supervised!({Finch, name: client, pools: %{default: [size: 8, count: 1]}})
    request = Finch.build(:get, ctx.url <> "/echo", headers(ctx))

    requests =
      for _ <- 1..8 do
        Task.async(fn ->
          for _ <- 1..60 do
            case Finch.request(request, client) do
              {:ok, %{status: status}} -> status
              # A cut can end the connection of the request that it hits.
              {:error, _} -> :cut
            end
          end
        end)
      end

    for n <- 2..40 do
      {:ok, _} = RouteSync.put_route(%{ctx.route | route_epoch: n, activation_id: "run-#{n}"}, ctx.opts)
      {:ok, _} = Mesh.Policy.reload(Map.put(TestSupport.policy(), :version, n), ctx.opts)
    end

    statuses = requests |> Task.await_many(30_000) |> List.flatten()
    assert 200 in statuses
    assert Enum.uniq(statuses) -- [200, 404, :cut] == []
    assert Finch.request!(request, client).status == 200
    assert registered(ctx) == {[0, 0, 0], 0}
  end

  test "a policy reload cuts established SSE when route permission is removed", ctx do
    ref = events(ctx)
    policy =
      TestSupport.policy()
      |> Map.put(:version, 2)
      |> put_in([:tenants, "t", :rules, Access.at(0), :capabilities], [:discover])

    assert {:ok, _} = Mesh.Policy.reload(policy, ctx.opts)
    assert_receive {^ref, {:error, _}}, 1_000
    assert StreamProxy.active_stream_count(ctx.server) == 0
  end

  for change <- [:audience, :activation, :url] do
    @tag change: change
    test "a route #{change} change cuts an established stream", ctx do
      ref = events(ctx)

      route =
        case ctx.change do
          :audience -> %{ctx.route | allow_groups: ["private"]}
          :activation -> %{ctx.route | activation_id: "second"}
          :url -> %{ctx.route | upstream_url: "http://127.0.0.1:1"}
        end

      {:ok, _} = RouteSync.put_route(%{route | route_epoch: 2}, ctx.opts)
      assert_receive {^ref, {:error, _}}, 1_000
      assert StreamProxy.active_stream_count(ctx.server) == 0
    end
  end

  test "credential expiry cuts established SSE without a route or policy change", ctx do
    principal = TestSupport.principal("short", "client")
    expiry = DateTime.add(DateTime.utc_now(), 1, :second)
    Stub.put_token(ctx.opts[:stub], "short", %{principal | expires_at: expiry})
    ref = events(ctx, "short")
    assert_receive {^ref, {:error, _}}, 2_000
    assert StreamProxy.active_stream_count(ctx.server) == 0
  end

  test "revocation latency includes propagation before the proxy saw the deny", ctx do
    ref = events(ctx)

    deny = %{
      kind: :route,
      route_id: ctx.route.route_id,
      tenant_id: "t",
      emitted_at_ms: System.system_time(:millisecond) - 16_000,
      revocation_version: 1
    }

    :ok = RouteSync.merge_remote_snapshot("peer", 1, [], [deny], ctx.opts)
    assert_receive {^ref, {:error, _}}, 1_000
    assert_cut(ctx.opts, 100)
  end

  test "a route retirement without a tenant cuts its streams at once", ctx do
    {:ok, other} =
      RouteSync.put_route(
        ctx.route
        |> Map.drop([:hostname, :owner_incarnation, :owner_node, :seq, :updated_at_ms])
        |> Map.put(:route_id, Hostname.mint_route_id()),
        ctx.opts
      )

    ref = events(ctx)
    kept = events(%{ctx | route: other})

    # A peer that never saw the route retires its ID like this.
    deny = %{
      kind: :route,
      route_id: ctx.route.route_id,
      tenant_id: nil,
      emitted_at_ms: System.system_time(:millisecond),
      revocation_version: 1,
      deleted: true
    }

    :ok = RouteSync.merge_remote_snapshot("peer", 1, [], [deny], ctx.opts)
    # The later recheck would give reason "revoked", not "route".
    assert_receive {^ref, {:error, _}}, 1_000
    assert StreamProxy.active_stream_count(ctx.server) == 1
    assert_metric(ctx.opts, ~s(session_mesh_stream_proxy_revocations_total{reason="route"} 1), 100)
    assert_receive {^kept, {:data, _}}, 1_000
  end

  defp assert_metric(_, expected, 0), do: flunk("missing metric: #{expected}")

  defp assert_metric(opts, expected, attempts) do
    body = Mesh.Metrics.render(metrics_table: opts[:metrics_table])

    if body =~ expected do
      :ok
    else
      Process.sleep(5)
      assert_metric(opts, expected, attempts - 1)
    end
  end

  defp assert_cut(_, 0), do: flunk("no revocation sample")

  defp assert_cut(opts, attempts) do
    body = Mesh.Metrics.render(metrics_table: opts[:metrics_table])

    if body =~ "session_mesh_revocation_cut_ms_count 1" do
      assert body =~ ~s(session_mesh_revocation_cut_ms_bucket{le="15000"} 0)
    else
      Process.sleep(5)
      assert_cut(opts, attempts - 1)
    end
  end

  test "route denial cuts an active SSE socket", ctx do
    ref = events(ctx)
    {:ok, _} = RouteSync.revoke_route("t", ctx.route.route_id, ctx.opts)
    assert_receive {^ref, {:error, _}}, 1_000
    assert StreamProxy.active_stream_count(ctx.server) == 0
  end

  test "lease expiry interrupts streams and refuses requests until renewal", ctx do
    ref = events(ctx)
    assert :ok = StreamProxy.expire_lease(ctx.server)
    refute StreamProxy.lease_valid?(ctx.server)
    assert_receive {^ref, {:error, _}}, 1_000
    request = Finch.build(:get, ctx.url, headers(ctx))
    assert Finch.request!(request, __MODULE__.Client).status == 503
    assert :ok = StreamProxy.renew_lease(ctx.server)
    assert StreamProxy.lease_valid?(ctx.server)
    assert Finch.request!(request, __MODULE__.Client).status == 200
  end

  @tag lease_ttl_ms: 300
  test "a hung route owner cannot renew the lease or block the expiry timer", ctx do
    ref = events(ctx)
    :ok = :sys.suspend(ctx.opts[:route_sync])

    try do
      assert_receive {^ref, {:error, _}}, 1_500
      refute StreamProxy.lease_valid?(ctx.server)
      assert StreamProxy.active_stream_count(ctx.server) == 0
    after
      :sys.resume(ctx.opts[:route_sync])
    end
  end

  test "an Envoy grant cannot outlive the verified endpoint binding", ctx do
    {:ok, route} =
      RouteSync.put_route(
        %{ctx.route | route_epoch: 2, endpoint_name: "web", upstream_url: nil},
        ctx.opts
      )

    endpoint = %{
      runtime_binding: %{actor_uid: route.owner_actor_uid, activation_id: route.activation_id},
      parked: false,
      upstream_uri: ctx.route.upstream_url
    }

    Stub.put_endpoint(ctx.opts[:stub], "t", route.owner_actor_uid, endpoint)
    response =
      Finch.build(:get, ctx.url <> "/.mesh/ext_authz/echo", headers(ctx))
      |> Finch.request!(__MODULE__.Client)

    assert response.status == 200
    selectors = Enum.filter(response.headers, fn {key, _} -> String.starts_with?(key, "x-mesh-") end)
    parked = %{endpoint | parked: true, upstream_uri: ""}
    Stub.put_endpoint(ctx.opts[:stub], "t", route.owner_actor_uid, parked)

    conn = Plug.Test.conn(:get, "http://#{route.hostname}/echo")
    conn = %{conn | req_headers: selectors}
    assert :error = StreamProxy.take_grant(conn, [endpoint_ttl_ms: 0] ++ ctx.opts)
    assert {:ok, %{parked: true, upstream_url: nil}} =
             RouteSync.lookup_route(route.route_id, ctx.opts)
  end

  test "the Envoy grant can be consumed only once", ctx do
    response =
      Finch.build(:get, ctx.url <> "/.mesh/ext_authz/echo", headers(ctx))
      |> Finch.request!(__MODULE__.Client)

    assert response.status == 200

    selectors =
      Enum.filter(response.headers, fn {key, _} -> String.starts_with?(key, "x-mesh-") end)

    req = Finch.build(:get, ctx.proxy <> "/echo", [{"host", ctx.route.hostname} | selectors])
    assert Finch.request!(req, __MODULE__.Client).status == 200
    assert Finch.request!(req, __MODULE__.Client).status == 403
  end

  defp selectors(ctx, path) do
    response =
      Finch.build(:get, ctx.url <> "/.mesh/ext_authz" <> path, headers(ctx))
      |> Finch.request!(__MODULE__.Client)

    assert response.status == 200
    Enum.filter(response.headers, fn {key, _} -> String.starts_with?(key, "x-mesh-") end)
  end

  defp take(ctx, selectors) do
    conn = Plug.Test.conn(:get, "http://#{ctx.route.hostname}/echo")
    StreamProxy.take_grant(%{conn | req_headers: selectors}, ctx.opts)
  end

  test "only one of many concurrent requests can take a grant", ctx do
    selectors = selectors(ctx, "/echo")
    results = 1..50 |> Task.async_stream(fn _ -> take(ctx, selectors) end, max_concurrency: 50)
    assert 1 == Enum.count(results, &match?({:ok, {:ok, _}}, &1))
  end

  test "an expired lease ends a pending grant, also after its renewal", ctx do
    selectors = selectors(ctx, "/echo")
    [{:lease, epoch, _}] = :ets.lookup(ctx.server, :lease)
    [grant] = :ets.match_object(ctx.server, {:_, :_, epoch, :_})
    :ok = StreamProxy.expire_lease(ctx.server)
    assert :ets.match_object(ctx.server, {:_, :_, :_, :_}) == []
    # A request that read the lease just before the expiry can still store its grant.
    :ets.insert(ctx.server, grant)
    assert :error = take(ctx, selectors)
    :ets.insert(ctx.server, grant)
    :ok = StreamProxy.renew_lease(ctx.server)
    assert :error = take(ctx, selectors)
    assert {:ok, _} = take(ctx, selectors(ctx, "/echo"))
  end

  test "a grant of an ended proxy never reaches the table of its successor", ctx do
    selectors = selectors(ctx, "/echo")
    [{handle, grant, epoch, _}] = :ets.match_object(ctx.server, {:_, :_, :_, :_})
    # A writer stops here, between its read of the lease and its write.
    assert {table, ^epoch} = lease = StreamProxy.open_lease(ctx.server)

    proxy = Process.whereis(ctx.server)
    monitor = Process.monitor(proxy)
    Process.exit(proxy, :kill)
    assert_receive {:DOWN, ^monitor, _, _, _}, 1_000
    {next, renewed} = await_lease(ctx.server, table)
    assert next != table and renewed != epoch

    assert :expired = StreamProxy.store_grant(lease, handle, grant)
    assert :ets.match_object(ctx.server, {:_, :_, :_, :_}) == []

    # The epoch alone also refuses it, if it did reach the new table.
    :ok = StreamProxy.store_grant({next, epoch}, handle, grant)
    assert :error = take(ctx, selectors)
    assert {:ok, _} = take(ctx, selectors(ctx, "/echo"))
  end

  test "the lease of a successor never admits a stream that its predecessor registered", ctx do
    stream = StreamProxy.stream(self(), ctx.route, TestSupport.principal("a", "client"), nil, "h")
    {{registry, _, _}, epoch} = registration = StreamProxy.register_stream(ctx.server, stream)
    # The registry has the identifier of one incarnation, not the shared name.
    assert is_reference(registry.grants) and is_reference(epoch)
    assert registered(ctx) == {[1, 1, 1], 1}

    proxy = Process.whereis(ctx.server)
    monitor = Process.monitor(proxy)
    Process.exit(proxy, :kill)
    assert_receive {:DOWN, ^monitor, _, _, _}, 1_000
    {_, renewed} = await_lease(ctx.server, registry.grants)
    assert renewed != epoch

    assert :expired = StreamProxy.admit_stream(registration, stream)
    assert registered(ctx) == {[0, 0, 0], 0}
    # No message of the old proxy stays for the next request of this process.
    assert {:messages, []} = Process.info(self(), :messages)

    again = StreamProxy.register_stream(ctx.server, stream)
    assert {:ok, _} = StreamProxy.admit_stream(again, stream)
  end

  test "a renewed lease with another epoch refuses a pending admission", ctx do
    stream = StreamProxy.stream(self(), ctx.route, TestSupport.principal("a", "client"), nil, "h")
    {open, _} = StreamProxy.register_stream(ctx.server, stream)
    assert StreamProxy.lease_valid?(ctx.server)
    assert :expired = StreamProxy.admit_stream({open, make_ref()}, stream)
    assert registered(ctx) == {[0, 0, 0], 0}
  end

  defp await_lease(server, old, attempts \\ 200) do
    lease =
      with table when table not in [:undefined, old] <- :ets.whereis(server),
           do: StreamProxy.open_lease(server)

    case lease do
      {_, _} ->
        lease

      _ when attempts > 0 ->
        Process.sleep(10)
        await_lease(server, old, attempts - 1)
    end
  end

  test "a grant ends after the handoff window and leaves no memory behind", ctx do
    selectors = selectors(ctx, "/echo")
    [{handle, _, _, deadline}] = :ets.match_object(ctx.server, {:_, :_, :_, :_})
    assert_in_delta deadline - System.monotonic_time(:millisecond), 5_000, 2_000
    past = System.monotonic_time(:millisecond) - 1
    true = :ets.update_element(ctx.server, handle, {4, past})
    assert :error = take(ctx, selectors)

    _ = selectors(ctx, "/echo")
    [{handle, _, _, _}] = :ets.match_object(ctx.server, {:_, :_, :_, :_})
    true = :ets.update_element(ctx.server, handle, {4, past})
    send(ctx.server, :discard)
    _ = :sys.get_state(ctx.server)
    assert :ets.match_object(ctx.server, {:_, :_, :_, :_}) == []
  end

  # Accepts connections and reports each request with the number of its connection.
  defp keepalive_upstream(answer) do
    test = self()
    {:ok, listener} = :gen_tcp.listen(0, [:binary, active: false, ip: {127, 0, 0, 1}, packet: :raw])
    {:ok, port} = :inet.port(listener)

    start_supervised!(
      {Task,
       fn ->
         for n <- Stream.iterate(1, &(&1 + 1)) do
           {:ok, socket} = :gen_tcp.accept(listener)
           pid = spawn_link(fn -> receive(do: (:go -> serve(socket, n, test, answer))) end)
           :ok = :gen_tcp.controlling_process(socket, pid)
           send(pid, :go)
         end
       end},
      id: :keepalive
    )

    "http://127.0.0.1:#{port}"
  end

  # Mint refuses an answer that comes before the end of the request, so read all
  # of a chunked body first.
  defp whole_request(socket, data \\ "") do
    with {:ok, more} <- :gen_tcp.recv(socket, 0) do
      data = data <> more
      chunked = data =~ ~r/^transfer-encoding: chunked\r$/im

      if String.ends_with?(data, if(chunked, do: "\r\n0\r\n\r\n", else: "\r\n\r\n")),
        do: {:ok, data},
        else: whole_request(socket, data)
    end
  end

  defp serve(socket, n, test, answer) do
    case whole_request(socket) do
      {:ok, request} ->
        send(test, {:served, n, request |> String.split(" ", parts: 2) |> hd()})
        answer.(socket, n)
        serve(socket, n, test, answer)

      {:error, _} ->
        send(test, {:closed, n})
    end
  end

  @answer "HTTP/1.1 200 OK\r\ncontent-length: 2\r\n\r\nok"

  defp fetch(ctx, method \\ :get, body \\ nil, token \\ "a") do
    Finch.build(method, ctx.url <> "/x", headers(ctx, token), body)
    |> Finch.request!(__MODULE__.Client)
  end

  # Sends one request and then waits until the pool has the connection.
  defp fetch_as(ctx, token) do
    assert fetch(ctx, :get, nil, token).body == "ok"
    _ = :sys.get_state(ctx.opts[:upstream_pool])
  end

  test "GET requests of one activation reuse the upstream connection", ctx do
    url = keepalive_upstream(fn socket, _ -> :gen_tcp.send(socket, @answer) end)
    {:ok, route} = RouteSync.put_route(%{ctx.route | route_epoch: 2, upstream_url: url}, ctx.opts)

    for _ <- 1..3 do
      response = fetch(ctx)
      assert {response.status, response.body} == {200, "ok"}
      # A response that arrives whole leaves with its length, not in chunks.
      assert {"content-length", "2"} in response.headers
      assert_receive {:served, 1, "GET"}, 1_000
      # The return of the connection does not delay the response.
      _ = :sys.get_state(ctx.opts[:upstream_pool])
    end

    assert fetch(ctx, :post, "a").status == 200
    assert_receive {:served, 2, "POST"}, 1_000

    {:ok, _} = RouteSync.put_route(%{route | route_epoch: 3, activation_id: "second"}, ctx.opts)
    assert fetch(ctx).status == 200
    assert_receive {:served, 3, "GET"}, 1_000
  end

  test "two callers of one sandbox never share an upstream connection", ctx do
    # This caller has the actor of "a", but another activation of it.
    a = TestSupport.principal("a", "client")
    next = %{a | runtime_binding: %{a.runtime_binding | activation_id: "second"}}
    Stub.put_token(ctx.opts[:stub], "a2", next)

    url = keepalive_upstream(fn socket, _ -> :gen_tcp.send(socket, @answer) end)
    {:ok, _} = RouteSync.put_route(%{ctx.route | route_epoch: 2, upstream_url: url}, ctx.opts)

    for {token, connection} <- [{"a", 1}, {"b", 2}, {"a2", 3}, {"a", 1}, {"b", 2}, {"a2", 3}] do
      fetch_as(ctx, token)
      assert_receive {:served, ^connection, "GET"}, 1_000
    end
  end

  test "a route without an activation gets a new upstream connection each time", ctx do
    url = keepalive_upstream(fn socket, _ -> :gen_tcp.send(socket, @answer) end)

    for {activation, n} <- [{nil, 1}, {"", 3}] do
      route = %{ctx.route | route_epoch: n + 1, activation_id: activation, upstream_url: url}
      {:ok, _} = RouteSync.put_route(route, ctx.opts)

      for connection <- [n, n + 1] do
        fetch_as(ctx, "a")
        assert_receive {:served, ^connection, "GET"}, 1_000
        assert_receive {:closed, ^connection}, 1_000
      end
    end
  end

  test "a request that Mint refuses does not go out again on a new connection", ctx do
    url = keepalive_upstream(fn socket, _ -> :gen_tcp.send(socket, @answer) end)
    {:ok, _} = RouteSync.put_route(%{ctx.route | route_epoch: 2, upstream_url: url}, ctx.opts)
    fetch_as(ctx, "a")
    assert_receive {:served, 1, "GET"}, 1_000

    # Bandit accepts this path, but Mint does not send it.
    {:ok, client} =
      :gen_tcp.connect({127, 0, 0, 1}, URI.parse(ctx.url).port, [:binary, active: false])

    lines = for {name, value} <- headers(ctx), do: [name, ": ", value, "\r\n"]
    :ok = :gen_tcp.send(client, ["GET /a|b HTTP/1.1\r\n", lines, "\r\n"])
    assert {:ok, "HTTP/1.1 502 " <> _} = :gen_tcp.recv(client, 0, 2_000)

    # The request took the idle connection, and no second one followed.
    assert_receive {:closed, 1}, 1_000
    refute_receive {:closed, 2}, 200
    refute_received {:served, _, _}
  end

  test "a GET that meets a closed idle connection goes out again, a POST never does", ctx do
    url =
      keepalive_upstream(fn
        socket, 1 ->
          if Process.put(:used, true),
            do: :gen_tcp.close(socket),
            else: :gen_tcp.send(socket, @answer)

        socket, _ ->
          :gen_tcp.send(socket, @answer)
      end)

    {:ok, _} = RouteSync.put_route(%{ctx.route | route_epoch: 2, upstream_url: url}, ctx.opts)
    assert fetch(ctx).body == "ok"
    _ = :sys.get_state(ctx.opts[:upstream_pool])
    assert fetch(ctx).body == "ok"
    for n <- [1, 1, 2], do: assert_receive({:served, ^n, "GET"}, 1_000)
  end

  test "unsolicited bytes never become the response of a later request", ctx do
    url =
      keepalive_upstream(fn socket, _ ->
        :gen_tcp.send(socket, @answer <> "HTTP/1.1 200 OK\r\ncontent-length: 4\r\n\r\nevil")
      end)

    {:ok, _} = RouteSync.put_route(%{ctx.route | route_epoch: 2, upstream_url: url}, ctx.opts)
    for _ <- 1..3, do: assert(fetch(ctx).body == "ok")
  end

  test "a cut closes a reused upstream connection at once", ctx do
    url =
      keepalive_upstream(fn socket, _ ->
        if Process.put(:used, true),
          do: :gen_tcp.send(socket, "HTTP/1.1 200 OK\r\ncontent-length: 9\r\n\r\npart"),
          else: :gen_tcp.send(socket, @answer)
      end)

    {:ok, _} = RouteSync.put_route(%{ctx.route | route_epoch: 2, upstream_url: url}, ctx.opts)
    assert fetch(ctx).body == "ok"
    _ = :sys.get_state(ctx.opts[:upstream_pool])

    ref =
      Finch.build(:get, ctx.url <> "/x", headers(ctx)) |> Finch.async_request(__MODULE__.Client)

    assert_receive {^ref, {:data, "part"}}, 2_000
    for _ <- 1..2, do: assert_receive({:served, 1, "GET"}, 1_000)
    {:ok, _} = RouteSync.revoke_route("t", ctx.route.route_id, ctx.opts)
    assert_receive {:closed, 1}, 1_000
    assert_receive {^ref, {:error, _}}, 1_000
    assert StreamProxy.active_stream_count(ctx.server) == 0
  end

  defmodule Hold do
    import Plug.Conn

    def init(observer), do: observer

    def call(conn, observer) do
      send(observer, {:charge_handle, get_req_header(conn, "x-mesh-charge-handle"), self()})

      receive do
        :answer -> send_resp(conn, 200, "done")
      after
        5_000 -> send_resp(conn, 504, "")
      end
    end
  end

  # Opens a request that the upstream holds, and returns the handle it received.
  defp held(ctx, path) do
    upstream =
      start_supervised!(
        {Bandit, plug: {Hold, self()}, ip: {127, 0, 0, 1}, port: 0, startup_log: false},
        id: :hold
      )

    {:ok, _} =
      RouteSync.put_route(%{ctx.route | route_epoch: 2, upstream_url: url(upstream)}, ctx.opts)

    {url, headers} =
      if path == :envoy do
        check =
          Finch.build(:get, ctx.url <> "/.mesh/ext_authz/hold", headers(ctx))
          |> Finch.request!(__MODULE__.Client)

        assert check.status == 200
        selectors = Enum.filter(check.headers, &String.starts_with?(elem(&1, 0), "x-mesh-"))
        {ctx.proxy, [{"host", ctx.route.hostname} | selectors]}
      else
        {ctx.url, headers(ctx)}
      end

    ref = Finch.build(:get, url <> "/hold", headers) |> Finch.async_request(__MODULE__.Client)
    assert_receive {:charge_handle, [handle], upstream}, 2_000
    %{ref: ref, handle: handle, upstream: upstream, sent: headers}
  end

  for path <- [:direct, :envoy] do
    @tag path: path
    test "the #{path} upstream receives a charge handle that ends with its request", ctx do
      %{ref: ref, handle: handle} = open = held(ctx, ctx.path)

      assert {:ok, %{principal: principal, route: route}} =
               StreamProxy.lookup_charge_handle(handle, ctx.opts)

      assert {principal.tenant_id, principal.actor_id} == {"t", "a"}
      assert {route.route_id, route.owner_actor_uid} == {ctx.route.route_id, "uid-app"}
      assert StreamProxy.lookup_charge_handle(handle <> "x", ctx.opts) == :error

      # The handle of the authorization answer is not the one of the upstream.
      for {"x-mesh-charge-handle", grant} <- open.sent do
        assert grant != handle
        assert StreamProxy.lookup_charge_handle(grant, ctx.opts) == :error
      end

      send(open.upstream, :answer)
      assert_receive {^ref, {:status, 200}}, 2_000
      assert_receive {^ref, :done}, 2_000
      assert StreamProxy.lookup_charge_handle(handle, ctx.opts) == :error
    end
  end

  for cut <- [:principal, :route, :lease] do
    @tag cut: cut
    test "a #{cut} cut ends the charge handle at once", ctx do
      %{handle: handle} = held(ctx, :direct)
      assert {:ok, _} = StreamProxy.lookup_charge_handle(handle, ctx.opts)

      case ctx.cut do
        :principal -> {:ok, _} = RouteSync.revoke_principal("t", "uid-a", ctx.opts)
        :route -> {:ok, _} = RouteSync.revoke_route("t", ctx.route.route_id, ctx.opts)
        :lease -> :ok = StreamProxy.expire_lease(ctx.server)
      end

      assert StreamProxy.lookup_charge_handle(handle, ctx.opts) == :error
      assert StreamProxy.active_stream_count(ctx.server) == 0
    end
  end

  test "a queued lookup never returns the handle of a request that died", ctx do
    %{handle: handle} = held(ctx, :direct)
    %{streams: streams} = :ets.lookup_element(ctx.server, :registry, 2)
    [{_, %{pid: pid}, _}] = :ets.tab2list(streams)
    assert {:ok, _} = StreamProxy.lookup_charge_handle(handle, ctx.opts)

    :ok = :sys.suspend(ctx.server)
    lookup = Task.async(fn -> StreamProxy.lookup_charge_handle(handle, ctx.opts) end)
    # The lookup is in the mailbox before the DOWN of the request.
    await_queued(ctx.server, handle)
    monitor = Process.monitor(pid)
    Process.exit(pid, :kill)
    assert_receive {:DOWN, ^monitor, _, _, _}, 1_000
    assert [{_, %{pid: ^pid}, _}] = :ets.tab2list(streams)
    :ok = :sys.resume(ctx.server)

    assert Task.await(lookup) == :error
    assert StreamProxy.active_stream_count(ctx.server) == 0
  end

  defp await_queued(server, handle, attempts \\ 200) do
    {:messages, messages} = server |> Process.whereis() |> Process.info(:messages)

    unless Enum.any?(messages, &match?({:"$gen_call", _, {:charge_handle, ^handle}}, &1)) do
      if attempts == 0, do: flunk("the lookup did not arrive")
      Process.sleep(10)
      await_queued(server, handle, attempts - 1)
    end
  end

  test "a lookup needs both rows of the handle", ctx do
    %{handle: handle} = held(ctx, :direct)
    %{streams: streams, handles: handles} = :ets.lookup_element(ctx.server, :registry, 2)

    for table <- [handles, streams] do
      [row] = :ets.tab2list(table)
      true = :ets.delete_object(table, row)
      assert StreamProxy.lookup_charge_handle(handle, ctx.opts) == :error
      true = :ets.insert(table, row)
      assert {:ok, _} = StreamProxy.lookup_charge_handle(handle, ctx.opts)
    end
  end

  test "a lookup without a proxy finds nothing", ctx do
    opts = Keyword.put(ctx.opts, :stream_proxy, :no_such_proxy)
    assert StreamProxy.lookup_charge_handle("handle", opts) == :error
  end

  test "an unverified selector cannot bypass the proxy listener", ctx do
    forged = [
      {"x-mesh-route-id", ctx.route.route_id},
      {"x-mesh-charge-handle", "attacker"} | headers(ctx)
    ]

    assert Finch.build(:get, ctx.proxy, forged)
           |> Finch.request!(__MODULE__.Client)
           |> Map.fetch!(:status) == 403
  end

  test "route login binds a one-use code and requires exact Origin for confirmation", ctx do
    host = ctx.route.hostname
    id = ctx.route.route_id

    get = fn path ->
      Finch.build(:get, ctx.url <> path, [{"host", host}]) |> Finch.request!(__MODULE__.Client)
    end

    assert get.("/.mesh/login").status == 302
    {:ok, code} = Login.issue_handoff_code(TestSupport.principal("a", "client"), id, ctx.opts)
    path = "/.mesh/callback?code=#{code}"
    assert %{status: 303, headers: response} = get.(path)
    assert get.(path).status == 401
    cookie = List.keyfind(response, "set-cookie", 0) |> elem(1) |> String.split(";") |> hd()

    for action <- ["interstitial", "wake"] do
      post = fn origin ->
        Finch.build(
          :post,
          ctx.url <> "/.mesh/#{action}/confirm",
          [{"host", host}, {"cookie", cookie}, {"origin", origin}],
          ""
        )
        |> Finch.request!(__MODULE__.Client)
      end

      assert post.("http://sibling.mesh.localhost").status == 403
      assert post.("http://" <> host).status == 303
    end

    assert Login.interstitial_confirmed?(id, "a", ctx.opts)
    assert Login.wake_click_confirmed?(id, "a", ctx.opts)
  end

  test "configuration bounds lease expiry and the local quickstart checks actual traffic" do
    refute Config.default().wedges.ingress.local_dev_only
    assert {:error, _} = Config.validate(%{wedges: %{ingress: %{lease_ttl_ms: 30_000}}})

    assert {:error, _} =
             Config.validate(%{
               wedges: %{ingress: %{local_dev_only: true, sandbox_domain: "app.example.org"}}
             })

    assert {:ok,
            %{
              authorized: 200,
              denied: 404,
              sse: "revoked",
              explain: %{route: :allow, reason: :direct_rule}
            }} =
             Mesh.CLI.run(~w(dev ingress), [])

    refute Process.whereis(Mesh.Supervisor.names(DevIngress)[:name])
  end
end
