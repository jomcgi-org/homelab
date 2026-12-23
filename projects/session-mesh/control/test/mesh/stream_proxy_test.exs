defmodule Mesh.StreamProxyTest do
  use ExUnit.Case, async: true
  alias Mesh.{Adapter.Stub, Config, DevIngress, RouteSync, StreamProxy, TestSupport}
  alias Mesh.Ingress.{Hostname, Login}

  setup tags do
    {:ok, config} =
      Config.validate(%{
        wedges: %{
          ingress: %{
            enabled: true,
            local_dev_only: true,
            lease_ttl_ms: tags[:lease_ttl_ms] || 20_000
          }
        }
      })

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
    %{opts: opts, server: opts[:stream_proxy], route: route, url: url(control), proxy: url(proxy)}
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
