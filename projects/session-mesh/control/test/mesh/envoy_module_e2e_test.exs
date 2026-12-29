defmodule Mesh.EnvoyModuleE2ETest do
  @moduledoc """
  The real control plane, Envoy and `libmesh_envoy.so`:

      warm:  client -> Envoy -> module -> upstream
      cold:  client -> Envoy -> module -> callout to this VM -> signed grant -> module -> upstream
      thin:  client -> Envoy -> ext_authz (this VM) -> signed grant -> module -> upstream

  A test with `fast_path: false` is thin. The listener `signed` has the thin
  module and no `ext_authz`. Only there can a test present a grant itself.
  """
  use ExUnit.Case
  import Mesh.EnvoyFixture, except: [setup_mesh: 2, events: 1, request: 4]
  alias Mesh.{Adapter.Stub, Config, DevIngress, EnvoyWire, Fuzz, IngressCorpus, Policy, RouteSync, StreamProxy, TestSupport}
  alias Mesh.Ingress.{EnvoyBootstrap, EnvoyControl, Headers, Hostname, Login}
  alias Mesh.Meter.{Broker, Outbox, ServiceTest.Ledger}

  if !Mesh.EnvoyFixture.binary() || !System.get_env("ENVOY_MODULE_DIR"),
    do: @moduletag(skip: "requires Envoy 1.40.2 and libmesh_envoy.so")

  @target "ate-target-actor"
  # Envoy holds a cut HTTP/1.1 socket for 0.1 s. The bound of MESH-8 is far above.
  @cut_ms 1_000
  @kinds [:sse, :websocket, :grpc]

  defmodule Upstream do
    @moduledoc false
    import Plug.Conn
    def init(observer), do: observer

    def call(%{request_path: "/events"} = conn, _) do
      conn
      |> put_resp_content_type("text/event-stream")
      |> send_chunked(200)
      |> beat("data: #{get_req_header(conn, "x-mesh-charge-handle")}\n\n")
    end

    def call(%{request_path: "/watch.Service/Watch"} = conn, _) do
      conn
      |> put_resp_header("content-type", "application/grpc")
      |> send_chunked(200)
      |> beat(<<0, 1::32, 65>>)
    end

    def call(%{request_path: "/echo.Service/Call"} = conn, observer),
      do: Mesh.StreamProxyTest.GrpcEcho.call(conn, observer)

    def call(%{request_path: "/headers"} = conn, _) do
      conn
      |> prepend_resp_headers([
        {"set-cookie", "app=1; Path=/"},
        {"set-cookie", "wide=1; Domain=mesh.localhost"},
        {"set-cookie", "__Host-mesh-session=forged; Path=/; Secure"},
        {"x-robots-tag", "all"},
        {"content-security-policy", "frame-ancestors *"}
      ])
      |> send_resp(200, "ok")
    end

    def call(conn, observer) do
      cert = get_peer_data(conn).ssl_cert
      # HTTP/2 has no Host header.
      headers = [{":authority", conn.host} | conn.req_headers]
      send(observer, {:upstream, conn.request_path, get_http_protocol(conn), headers, cert})
      DevIngress.Sandbox.call(conn, [])
    end

    defp beat(conn, data) do
      case chunk(conn, data) do
        {:ok, conn} ->
          Process.sleep(20)
          beat(conn, data)

        {:error, _} ->
          conn
      end
    end
  end

  defp policy(version, zones \\ ["reviewer", "builder"]) do
    rules = for zone <- zones, do: %{from_zone: "client", to_zone: zone, capabilities: [:discover, :route]}
    tenant = %{admin_zones: ["admin"], rules: rules}
    %{version: version, tenants: %{"t" => tenant, "t2" => tenant}}
  end

  defp start(context, ingress \\ %{}, upstream \\ []) do
    dir = Mesh.EnvoyModuleFake.dir()
    socket = Path.join(dir, "control.sock")
    fast = Map.get(context, :fast_path, true)
    module = %{enabled: true, control_socket: socket, fast_path: fast}
    module = Map.merge(module, ingress[:envoy_module] || %{})

    ingress =
      Map.merge(ingress, %{
        enabled: true,
        auth_host: "auth.example.net",
        upstream_target_header: @target,
        envoy_module: module
      })

    meter = %{enabled: true, charge_handle_admit_zones: ["edge"]}
    {:ok, config} = Config.validate(%{wedges: %{ingress: ingress}, extensions: %{meter: meter}})
    namespace = Module.concat(__MODULE__, "T#{:erlang.phash2(context.test)}")

    opts =
      Mesh.Supervisor.names(namespace) ++
        [
          config: config,
          initial_policy: policy(1),
          port: 0,
          rate_limit: 100_000,
          meter_data_dir: Path.join(dir, "unused-outbox")
        ]

    sup = start_supervised!({Mesh.Supervisor, opts})
    # There is no listener for Mesh.StreamProxy.
    assert [control] = for({{Bandit, _}, pid, _, _} <- Supervisor.which_children(sup), do: pid)
    refute List.keymember?(Supervisor.which_children(sup), :mesh_stream_proxy, 0)
    client = Module.concat(namespace, Client)
    start_supervised!({Finch, name: client})

    listener =
      start_supervised!(
        {Bandit, Keyword.merge([plug: {Upstream, self()}, ip: {127, 0, 0, 1}, port: 0, startup_log: false], upstream)}
      )

    for {id, tenant} <- [{"a", "t"}, {"b", "t"}, {"c", "t2"}] do
      Stub.put_token(opts[:stub], id, %{TestSupport.principal(id, "client", tenant) | groups: ["readers"]})
    end

    address = module[:upstream_cluster_address]

    bootstrap = [
      port: 0,
      admin_port: 0,
      control_port: port(control),
      secrets_dir: dir,
      envoy_module: [
        control_socket: socket,
        fast_path: fast,
        upstream_target_header: @target,
        upstream_tls: config.wedges.ingress.upstream_tls,
        upstream_cluster_address: address,
        upstream_cluster_port: address && port(listener)
      ] ++ Map.get(context, :envoy, [])
    ]

    for {path, secret} <- EnvoyBootstrap.secrets(bootstrap), do: File.write!(path, secret)
    env = %{"ENVOY_DYNAMIC_MODULES_SEARCH_PATH" => System.fetch_env!("ENVOY_MODULE_DIR")}
    envoy = bootstrap |> EnvoyBootstrap.yaml() |> with_signed_listener() |> launch(dir, client, env)

    ctx = %{
      opts: opts,
      sup: sup,
      dir: dir,
      client: client,
      url: envoy.listeners["mesh_ingress"],
      signed: envoy.listeners["signed"],
      control: "http://127.0.0.1:#{port(control)}",
      upstream: "http://127.0.0.1:#{port(listener)}"
    }

    leased(ctx)
    Map.put(ctx, :route, put(ctx))
  end

  defp leased(ctx) do
    eventually(fn ->
      Process.whereis(ctx.opts[:envoy_control]) && EnvoyControl.lease_valid?(ctx.opts[:envoy_control])
    end)
  end

  defp with_signed_listener(yaml) do
    {:ok, bootstrap} = YamlElixir.read_from_string(yaml)

    update_in(bootstrap["static_resources"]["listeners"], fn [listener] ->
      [%{"filters" => [%{"typed_config" => manager} = filter]}] = listener["filter_chains"]
      filters = Enum.take(manager["http_filters"], -2) |> Enum.map(&thin/1)
      [host] = manager["route_config"]["virtual_hosts"]
      routes = Enum.reject(host["routes"], & &1["typed_per_filter_config"])
      manager = %{manager | "http_filters" => filters}
      manager = put_in(manager["route_config"]["virtual_hosts"], [%{host | "routes" => routes}])
      chain = %{"filters" => [%{filter | "typed_config" => manager}]}
      [listener, %{listener | "name" => "signed", "filter_chains" => [chain]}]
    end)
    # Envoy then names the cause of a failed connection in its 503.
    |> Map.put("layered_runtime", %{
      "layers" => [
        %{
          "name" => "test",
          "static_layer" => %{
            "envoy.reloadable_features.hide_transport_failure_reason_in_response_body" => false
          }
        }
      ]
    })
    |> Jason.encode!()
  end

  defp thin(%{"name" => "mesh_stream_proxy"} = filter) do
    update_in(filter["typed_config"]["filter_config"]["value"], fn config ->
      config |> Jason.decode!() |> Map.drop(["fast_path", "control_cluster"]) |> Jason.encode!()
    end)
  end

  defp thin(filter), do: filter

  defp put(ctx, change \\ %{}) do
    route = %{
      route_id: Hostname.mint_route_id(),
      shard: "a",
      tenant_id: "t",
      owner_actor_id: "app",
      owner_actor_uid: "uid-app",
      owner_zone: "reviewer",
      activation_id: "first",
      runtime_ref: "space/app",
      upstream_url: ctx.upstream,
      allow_groups: ["readers"],
      interstitial_enabled: false
    }

    {:ok, route} = RouteSync.put_route(Map.merge(route, change), ctx.opts)
    route
  end

  # The module learns a route soon after `put`. Until then, a request asks the
  # control plane.
  defp put_warm(ctx, change \\ %{}) do
    route = put(ctx, change)
    barrier(ctx)
    route
  end

  defp get(ctx, path \\ "/", headers \\ auth(), options \\ []) do
    host = (options[:route] || ctx.route).hostname
    url = options[:url] || ctx.url

    Finch.build(options[:method] || :get, url <> path, [{"host", host} | headers], options[:body])
    |> Finch.request!(ctx.client)
  end

  defp token({:session, cookie, host}), do: [{"cookie", cookie}, {"origin", "https://" <> host}]
  defp token(id), do: [{"x-mesh-authorization", "Bearer " <> id}]

  # A browser that signed in to this route.
  defp session(ctx, route, id \\ "a", options \\ []) do
    principal = %{TestSupport.principal(id, "client") | groups: ["readers"]}
    {:ok, code} = Login.issue_handoff_code(principal, route.route_id, ctx.opts)
    {:ok, session} = Login.exchange_handoff_code(code, route.route_id, options ++ ctx.opts)
    {:session, session.cookie_name <> "=" <> session.cookie_value, route.hostname}
  end

  # The ext_authz requests that this VM answered.
  defp asked(ctx) do
    %{status: 200, body: body} = get(ctx, "/metrics", [], url: ctx.control)

    ~r/^session_mesh_ingress_requests_total\{([^}]*)\} (\d+)$/m
    |> Regex.scan(body, capture: :all_but_first)
    |> Enum.map(fn [labels, count] -> if labels =~ ~s(mode="ext_authz"), do: String.to_integer(count), else: 0 end)
    |> Enum.sum()
  end

  for fast <- [true, false] do
    @tag fast_path: fast
    test "HTTP/1.1 requests keep their data and lose every private header (fast_path: #{fast})", context do
      ctx = start(context)

      forged = [
        {"cookie", "app=ok; __Host-mesh-session=drop"},
        {"authorization", "Basic app"},
        {"x-mesh-envoy-grant", "a.b"},
        {"x-envoy-original-dst-host", "192.0.2.1:80"},
        {@target, "other/victim"},
        {"x-mesh-forged", "forged"},
        {"x-mesh-user", "forged"},
        {"x-mesh-groups", "admins"},
        {"x-mesh-charge-handle", "forged"},
        {"x-runtime-owner", "forged"},
        {"x-actor-uid", "forged"},
        {"x-forwarded-for", "192.0.2.1"},
        {"x-forwarded-host", "forged"},
        {"forwarded", "for=192.0.2.1"},
        {"traceparent", "forged"},
        {"tracestate", "forged"},
        {"baggage", "forged"},
        {"via", "forged"}
      ]

      assert %{status: 200, headers: response, body: body} =
               get(ctx, "/echo?q=1&q=%2F", forged ++ auth(), method: :post, body: "data")

      assert %{"headers" => seen, "method" => "POST", "body" => "data", "query" => "q=1&q=%2F"} =
               Jason.decode!(body)

      assert seen["cookie"] == "app=ok"
      assert seen["authorization"] == "Basic app"
      assert seen["host"] == ctx.route.hostname
      assert seen[@target] == "space/app"
      assert seen["x-mesh-user"] == Headers.pseudonymous_user(ctx.route.route_id, "t", "a")
      assert seen["x-mesh-groups"] == "readers"
      assert seen["x-mesh-route-id"] == ctx.route.route_id
      assert seen["x-mesh-target-actor-uid"] == "uid-app"
      assert seen["x-mesh-target-activation-id"] == "first"
      assert byte_size(seen["x-mesh-charge-handle"]) == 32
      assert "00-" <> _ = seen["traceparent"]

      private = ~w(x-mesh-authorization x-mesh-envoy-grant x-mesh-forged x-runtime-owner x-actor-uid
                   x-forwarded-for x-forwarded-host x-forwarded-proto forwarded tracestate baggage via
                   x-envoy-external-address x-envoy-auth-headers-to-remove)

      for name <- private, do: refute(seen[name], name)
      refute body =~ "forged"
      assert Headers.values(response, "set-cookie") == ["app=saved; Path=/"]

      # A cookie of the mesh alone leaves nothing, and no group means an empty value.
      zones = put(ctx, %{allow_groups: nil, allow_zones: ["client"]})
      only = [{"cookie", "__Host-mesh-session=drop"}, {"x-mesh-groups", "admins"} | auth()]
      seen = Jason.decode!(get(ctx, "/", only, route: zones).body)["headers"]
      refute seen["cookie"]
      assert seen["x-mesh-groups"] in [nil, ""]

      # The mesh writes these, and the sandbox cannot add to them.
      assert %{status: 200, headers: response, body: "ok"} = get(ctx, "/headers")
      assert Headers.values(response, "set-cookie") == ["app=1; Path=/"]
      assert Headers.values(response, "x-robots-tag") == ["noindex"]
      assert Headers.values(response, "content-security-policy") == ["frame-ancestors 'none'"]
      refute List.keymember?(response, "x-mesh-envoy-grant", 0)

      # The control routes do not run the module, and denials pass through.
      assert get(ctx, "/.mesh/ext_authz").status == 404
      assert get(ctx, "/.mesh/meter/admit").status == 404
      assert get(ctx, "/.mesh/login", []).status == 302
      assert get(ctx, "/", []).status == 401
      assert get(ctx, "/", token("c")).status == 404
      assert get(ctx, "/.mesh/other").status == 404
    end

    @tag fast_path: fast
    test "a browser gets the confirmation page from the module (fast_path: #{fast})", context do
      ctx = start(context)
      route = put(ctx, %{interstitial_enabled: true})
      {:ok, code} = Login.issue_handoff_code(TestSupport.principal("a", "client"), route.route_id, ctx.opts)
      {:ok, session} = Login.exchange_handoff_code(code, route.route_id, ctx.opts)

      browser = [
        {"cookie", session.cookie_name <> "=" <> session.cookie_value},
        {"accept", "text/html"},
        {"sec-fetch-mode", "navigate"}
      ]

      assert %{status: 200, headers: headers, body: page} = get(ctx, "/", browser ++ auth(), route: route)
      assert page =~ "This sandbox serves untrusted content."
      assert Headers.values(headers, "content-type") == ["text/html; charset=utf-8"]
      assert Headers.values(headers, "content-security-policy") == ["frame-ancestors 'none'"]
      assert Headers.values(headers, "x-robots-tag") == ["noindex"]
      refute_received {:upstream, _, _, _, _}

      :ok = Login.confirm_interstitial(RouteSync.binding_id(route), "a", ctx.opts)
      assert %{status: 200, body: page} = get(ctx, "/", browser ++ auth(), route: route)
      refute page =~ "untrusted content"
    end
  end

  for fast <- [true, false] do
    @tag fast_path: fast
    test "a browser gets the wake page of a parked sandbox, and then the sandbox (fast_path: #{fast})", context do
      ctx = start(context)
      parked = put(ctx, %{parked: true, owner_actor_uid: "uid-parked"})

      Stub.put_endpoint(ctx.opts[:stub], "t", "uid-parked", %{
        runtime_binding: %{actor_uid: "uid-parked", activation_id: "first-resumed", runtime_ref: "space/parked"},
        upstream_uri: ctx.upstream,
        parked: false
      })

      browser = [{"accept", "text/html"}, {"sec-fetch-mode", "navigate"} | token(session(ctx, parked))]
      assert %{status: 202, headers: headers, body: page} = get(ctx, "/", browser, route: parked)
      assert page == "<p>Waking sandbox…</p>"
      assert Headers.values(headers, "refresh") == ["2"]
      assert Headers.values(headers, "content-type") == ["text/html; charset=utf-8"]
      assert Headers.values(headers, "content-security-policy") == ["frame-ancestors 'none'"]
      assert Headers.values(headers, "x-robots-tag") == ["noindex"]
      refute List.keymember?(headers, "x-mesh-envoy-grant", 0)

      # The page loads again until the sandbox answers.
      eventually(fn ->
        response = get(ctx, "/", browser, route: parked)
        assert response.status in [200, 202]
        response.status == 200 and Jason.decode!(response.body)["headers"][@target] == "space/parked"
      end)

      assert Stub.wakes(ctx.opts[:stub]) == [{"t", "uid-parked", "first"}]
    end
  end

  # The rules of Mesh.EnvoyHeadersPropertyTest, for each way to a decision.
  for {way, fast, ttl} <- [{"thin", false, 0}, {"cold", true, 0}, {"warm", true, 5_000}] do
    @tag fast_path: fast, caller_cache_ttl_ms: ttl, timeout: 180_000
    test "requests and responses obey the header rules of the stream proxy (#{way})", context do
      responses = start_supervised!({Agent, fn -> [] end})
      plug = {EnvoyWire.Upstream, {self(), responses}}
      ctx = start(context, %{caller_cache_ttl_ms: context.caller_cache_ttl_ms}, plug: plug)
      wire = %{responses: responses, identity: EnvoyWire.identity(ctx.route), joined: not context.fast_path}
      ctx = Map.merge(ctx, wire)
      protocol = fn -> Enum.random([:http1, :http2]) end

      Fuzz.run("MESH_INGRESS_FUZZ", 100, [:http1, :http2, :denied], fn -> {protocol.(), IngressCorpus.request("mesh")} end, fn
        protocol, items -> EnvoyWire.check_request(ctx, protocol, items)
      end)

      Fuzz.run("MESH_INGRESS_FUZZ", 100, [:http1, :http2], fn -> {protocol.(), IngressCorpus.response()} end, fn
        protocol, items -> EnvoyWire.check_response(ctx, protocol, items)
      end)

      EnvoyWire.check_edge_cases(ctx)
      EnvoyWire.check_connection(ctx)
      {:session, cookie, _} = session(ctx, ctx.route)
      EnvoyWire.check_session(ctx, cookie)
      EnvoyWire.check_second_session(ctx, cookie)
    end
  end

  test "one grant admits one request, on its own host and path", context do
    ctx = start(context)

    mint = fn path ->
      %{status: 200, headers: headers} =
        get(ctx, "/.mesh/ext_authz" <> path, auth(), url: ctx.control)

      Enum.filter(headers, fn {name, _} -> name == "x-mesh-envoy-grant" end)
    end

    assert [{_, value}] = grant = mint.("/one?q=1")
    # The same path from the public listener proves nothing to the module.
    assert get(ctx, "/one", grant).status == 401
    assert get(ctx, "/one", grant, url: ctx.signed).status == 200
    assert %{status: 403, body: "forbidden"} = get(ctx, "/one", grant, url: ctx.signed)

    [signed, mac] = String.split(value, ".")
    <<first, rest::binary>> = mac
    changed = <<if(first == ?A, do: ?B, else: ?A), rest::binary>>

    for {path, headers, options} <- [
          {"/one", [], []},
          {"/one", [{"x-mesh-envoy-grant", signed <> "." <> changed}], []},
          {"/other", mint.("/one"), []},
          {"/one", mint.("/one"), [method: :head]},
          {"/one", mint.("/one"), [route: put(ctx)]}
        ] do
      assert get(ctx, path, headers, [url: ctx.signed] ++ options).status == 403
    end

    # A revocation also ends the grants from before it.
    grant = mint.("/one")
    {:ok, _} = RouteSync.revoke_principal("t", "uid-a", ctx.opts)
    barrier(ctx)
    assert get(ctx, "/one", grant, url: ctx.signed).status == 403
  end

  # An answer of the module proves that it applied each cut from before.
  defp barrier(ctx), do: EnvoyControl.lookup_charge_handle("none", ctx.opts)

  test "a changed route admits its next request at once", context do
    ctx = start(context)

    for epoch <- 2..40 do
      change = %{route_id: ctx.route.route_id, route_epoch: epoch, activation_id: "a#{epoch}"}
      put(ctx, change)
      results = for _ <- 1..3, do: Task.async(fn -> get(ctx) end)

      for %{status: 200, body: body} <- Task.await_many(results) do
        assert Jason.decode!(body)["headers"]["x-mesh-target-activation-id"] == "a#{epoch}"
      end
    end
  end

  for fast <- [true, false] do
    @tag fast_path: fast
    test "gRPC passes frames and trailers over HTTP/2 (fast_path: #{fast})", context do
      ctx = start(context)
      frame = <<0, 3::32, 10, 1, 65>>
      {http, ref} = grpc(ctx, ctx.route, "a", "/echo.Service/Call", :stream)
      {:ok, http} = Mint.HTTP.stream_request_body(http, ref, frame)
      {:ok, http} = Mint.HTTP.stream_request_body(http, ref, :eof)
      events = until_done(http, ref)
      assert_receive {:upstream, :"HTTP/2", ["trailers"]}
      assert {:status, ref, 200} in events
      assert {:data, ref, frame} in events
      assert [{:headers, ^ref, trailers}, {:done, ^ref}] = Enum.take(events, -2)
      assert {"grpc-status", "0"} in trailers
      assert {"grpc-message", "complete"} in trailers

      # The 404 becomes the status of gRPC.
      {http, ref} = grpc(ctx, ctx.route, "c", "/echo.Service/Call", "")
      assert [{:headers, ^ref, denied}] = for({:headers, _, _} = event <- until_done(http, ref), do: event)
      assert {"grpc-status", "12"} in denied
    end
  end

  defp grpc(ctx, route, token, path, body) do
    {:ok, http} =
      Mint.HTTP.connect(:http, "127.0.0.1", URI.parse(ctx.url).port,
        hostname: route.hostname,
        protocols: [:http2],
        mode: :passive
      )

    # The authority has the port here, so the origin of a browser has it too.
    token = with {:session, cookie, host} <- token, do: {:session, cookie, "#{host}:#{URI.parse(ctx.url).port}"}
    headers = [{"content-type", "application/grpc"}, {"te", "trailers"} | token(token)]
    {:ok, http, ref} = Mint.HTTP.request(http, "POST", path, headers, body)
    {http, ref}
  end

  defp until_done(http, ref, events \\ []) do
    if {:done, ref} in events do
      events
    else
      {:ok, http, more} = Mint.HTTP.recv(http, 0, 3_000)
      until_done(http, ref, events ++ more)
    end
  end

  # ---- long streams ----

  # Opens a stream in its own process, which reports the end of it.
  defp open(ctx, kind, route, token \\ "a") do
    test = self()
    tag = {kind, route.route_id, token}

    pid =
      spawn_link(fn ->
        read = stream(ctx, kind, route, token)
        send(test, {:opened, tag, read.()})
        wait_end(read)
        send(test, {:ended, tag, System.monotonic_time(:microsecond)})
      end)

    assert_receive {:opened, ^tag, first}, 5_000
    %{tag: tag, pid: pid, first: first}
  end

  defp wait_end(read), do: if(read.() != :ended, do: wait_end(read))

  # Each reader returns some data, or :ended after a reset or a close.
  defp stream(ctx, :sse, route, token) do
    socket = connect(ctx, ["GET /events HTTP/1.1\r\nHost: ", route.hostname, bearer(token), "\r\n\r\n"])
    assert "HTTP/1.1 200 " <> _ = read_head(socket)
    fn -> received(:gen_tcp.recv(socket, 0, 10_000)) end
  end

  defp stream(ctx, :websocket, route, token) do
    socket =
      connect(ctx, [
        ["GET /ws HTTP/1.1\r\nHost: ", route.hostname, bearer(token)],
        "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13",
        "\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n"
      ])

    head = read_head(socket)
    assert "HTTP/1.1 101 " <> _ = head
    assert head =~ "x-robots-tag: noindex"
    refute head =~ "content-security-policy"
    # A masked text frame carrying "ok".
    :ok = :gen_tcp.send(socket, <<129, 130, 1, 2, 3, 4, 110, 105>>)
    fn -> received(:gen_tcp.recv(socket, 0, 10_000)) end
  end

  defp stream(ctx, :grpc, route, token) do
    {http, ref} = grpc(ctx, route, token, "/watch.Service/Watch", "")
    Process.put(:http, admitted(http, ref))

    fn ->
      case Mint.HTTP.recv(Process.get(:http), 0, 10_000) do
        {:ok, http, events} ->
          Process.put(:http, http)
          if Enum.any?(events, &match?({:error, ^ref, _}, &1)), do: :ended, else: events

        {:error, _, reason, _} ->
          assert reason.reason == :closed
          :ended
      end
    end
  end

  # The first data can be the settings of HTTP/2, before any answer.
  defp admitted(http, ref) do
    {:ok, http, events} = Mint.HTTP.recv(http, 0, 5_000)

    case for({:status, ^ref, status} <- events, do: status) do
      [] -> admitted(http, ref)
      [200] -> http
    end
  end

  defp received({:ok, data}), do: data
  defp received({:error, reason}) when reason in [:closed, :econnreset], do: :ended

  defp bearer({:session, cookie, host}), do: "\r\ncookie: #{cookie}\r\norigin: https://#{host}"
  defp bearer(token), do: "\r\nx-mesh-authorization: Bearer #{token}"

  defp connect(ctx, request) do
    port = URI.parse(ctx.url).port
    {:ok, socket} = :gen_tcp.connect({127, 0, 0, 1}, port, [:binary, active: false])
    :ok = :gen_tcp.send(socket, request)
    socket
  end

  defp read_head(socket, data \\ "") do
    {:ok, byte} = :gen_tcp.recv(socket, 1, 5_000)
    data = data <> byte
    if String.ends_with?(data, "\r\n\r\n"), do: data, else: read_head(socket, data)
  end

  defp cut(ctx, cause, route, token, action) do
    streams = for kind <- @kinds, do: open(ctx, kind, route, token)
    # A refresh of the authority or of the vector ends nothing.
    refute_receive {:ended, _, _}, 100
    started = System.monotonic_time(:microsecond)
    action.()

    for %{tag: {kind, _, _} = tag} <- streams do
      assert_receive {:ended, ^tag, at}, @cut_ms, "#{cause} did not end #{kind}"
      IO.puts("envoy_module cut #{cause} #{kind}: #{Float.round((at - started) / 1000, 1)} ms")
    end
  end

  test "each revocation cuts its own SSE, WebSocket and gRPC streams", context do
    ctx = start(context)
    opts = ctx.opts
    bystanders = for kind <- @kinds, do: open(ctx, kind, ctx.route, "b")

    route = put(ctx)
    cut(ctx, :route, route, "a", fn -> {:ok, _} = RouteSync.revoke_route("t", route.route_id, opts) end)
    assert get(ctx, "/", auth(), route: route).status == 404

    route = put(ctx)

    cut(ctx, :route_changed, route, "a", fn ->
      put(ctx, %{route_id: route.route_id, route_epoch: 2, activation_id: "second"})
    end)

    assert get(ctx, "/", auth(), route: route).status == 200

    cut(ctx, :principal, ctx.route, "a", fn ->
      {:ok, _} = RouteSync.revoke_principal("t", "uid-a", opts)
    end)

    assert get(ctx).status == 404

    foreign = put(ctx, %{tenant_id: "t2"})
    cut(ctx, :tenant, foreign, "c", fn -> {:ok, _} = RouteSync.kill_tenant("t2", opts) end)
    assert get(ctx, "/", token("c"), route: foreign).status == 404

    # Only a policy, a lapse or a lost control plane ends the other streams.
    for %{pid: pid} <- bystanders, do: assert(Process.alive?(pid))
    # The same edges in a new version end nothing.
    reload = fn policy -> {:ok, _} = Policy.reload(policy, server: opts[:policy]) end
    reload.(policy(2))
    refute_receive {:ended, _, _}, 200
    reload.(policy(3, ["builder"]))
    for %{tag: tag} <- bystanders, do: assert_receive({:ended, ^tag, _}, @cut_ms)
    assert get(ctx, "/", token("b")).status == 404
    reload.(policy(4))

    cut(ctx, :policy, ctx.route, "b", fn -> reload.(policy(5, [])) end)
    reload.(policy(6))
    assert get(ctx, "/", token("b")).status == 200
    control = opts[:envoy_control]
    cut(ctx, :lease, ctx.route, "b", fn -> :ok = EnvoyControl.expire_lease(control) end)
    assert %{status: 503} = get(ctx, "/", token("b"))
    :ok = EnvoyControl.renew_lease(control)
    leased(ctx)
    assert get(ctx, "/", token("b")).status == 200

    cut(ctx, :lost_control_plane, ctx.route, "b", fn ->
      Process.exit(Process.whereis(control), :kill)
    end)

    # The module connects again by itself.
    leased(ctx)
    assert get(ctx, "/", token("b")).status == 200
  end

  @tag fast_path: false
  test "without the warm path, a new policy cuts every stream", context do
    ctx = start(context)
    cut(ctx, :policy, ctx.route, "a", fn -> {:ok, _} = Policy.reload(policy(2), server: ctx.opts[:policy]) end)
    assert get(ctx).status == 200
    assert asked(ctx) > 3
  end

  # ---- the warm path ----

  test "a browser session never asks the control plane", context do
    ctx = start(context)
    {:session, cookie, host} = session = session(ctx, ctx.route)
    assert asked(ctx) == 0

    for n <- 1..5 do
      headers = [{"cookie", "app=#{n}; " <> cookie}, {"x-mesh-user", "forged"}, {"traceparent", "forged"}]
      assert %{status: 200, headers: response, body: body} = get(ctx, "/a?n=#{n}", headers)
      assert %{"headers" => seen, "query" => query} = Jason.decode!(body)
      assert query == "n=#{n}"
      assert seen["cookie"] == "app=#{n}" and seen["host"] == host
      # The same user as on the cold path.
      assert seen["x-mesh-user"] == Headers.pseudonymous_user(ctx.route.route_id, "t", "a")
      assert seen["x-mesh-groups"] == "readers" and seen[@target] == "space/app"
      assert seen["x-mesh-target-actor-uid"] == "uid-app" and byte_size(seen["x-mesh-charge-handle"]) == 32
      assert "00-" <> _ = seen["traceparent"]
      refute seen["x-mesh-envoy-grant"]
      assert Headers.values(response, "content-security-policy") == ["frame-ancestors 'none'"]
      assert Headers.values(response, "x-robots-tag") == ["noindex"]
    end

    # A body, and each kind of stream.
    data = String.duplicate("x", 200_000)
    assert %{status: 200, body: body} = get(ctx, "/echo", token(session), method: :post, body: data)
    assert Jason.decode!(body)["body"] == data
    for kind <- @kinds, do: open(ctx, kind, ctx.route, session)

    # The module also refuses by itself.
    assert get(ctx, "/", [{"cookie", cookie}], method: :post, body: "x").status == 403
    assert get(ctx, "/", [{"cookie", cookie <> "; " <> cookie}]).status == 401
    assert %{status: 401, headers: headers, body: "unauthorized"} = get(ctx, "/", token(session), route: put_warm(ctx))
    assert Headers.values(headers, "x-robots-tag") == ["noindex"]
    {http, ref} = grpc(ctx, ctx.route, {:session, cookie, "evil.example.net"}, "/echo.Service/Call", "")
    assert [{:headers, ^ref, denied}] = for({:headers, _, _} = event <- until_done(http, ref), do: event)
    assert {"grpc-status", "7"} in denied

    # A revocation outlasts the cut, and the cookie is still valid.
    other = session(ctx, ctx.route, "b")
    assert get(ctx, "/", token(other)).status == 200
    {:ok, _} = RouteSync.revoke_principal("t", "uid-a", ctx.opts)
    for kind <- @kinds, tag = {kind, ctx.route.route_id, session}, do: assert_receive({:ended, ^tag, _}, @cut_ms)
    assert %{status: 404, body: "not found"} = get(ctx, "/", token(session))
    assert get(ctx, "/", token(other)).status == 200
    assert asked(ctx) == 0
  end

  test "a bearer asks once, and the module then has it for the time of the cache", context do
    ctx = start(context, %{caller_cache_ttl_ms: 5_000})
    assert get(ctx).status == 200
    assert asked(ctx) == 1
    # The caller is on its way to the module.
    barrier(ctx)

    for _ <- 1..5 do
      seen = Jason.decode!(get(ctx).body)["headers"]
      assert seen["x-mesh-user"] == Headers.pseudonymous_user(ctx.route.route_id, "t", "a")
      refute seen["x-mesh-authorization"]
    end

    # One caller has one entry for all routes.
    assert get(ctx, "/", auth(), route: put_warm(ctx)).status == 200
    assert get(ctx, "/", auth(), route: put_warm(ctx, %{allow_groups: ["others"]})).status == 403
    assert asked(ctx) == 1
    assert get(ctx, "/", token("b")).status == 200
    assert asked(ctx) == 2
    {:ok, _} = RouteSync.revoke_principal("t", "uid-a", ctx.opts)
    barrier(ctx)
    assert get(ctx).status == 404
    assert asked(ctx) == 2
  end

  test "what the module cannot decide goes to the control plane", context do
    ctx = start(context, %{launch_zones: ["client"]})
    html = {"accept", "text/html"}
    count = fn expected, request ->
      before = asked(ctx)
      response = request.()
      assert asked(ctx) - before == expected
      response
    end

    # No credential: a browser signs in, and any other client gets a 401.
    assert %{status: 302, headers: headers} = count.(1, fn -> get(ctx, "/", [html]) end)
    assert Headers.values(headers, "location") == ["/.mesh/login"]
    assert Headers.values(headers, "cache-control") == ["no-store"]
    assert Headers.values(headers, "x-robots-tag") == ["noindex"]
    assert %{status: 401, body: "unauthorized"} = count.(1, fn -> get(ctx, "/", []) end)

    # The bare domain has the launcher.
    apex = %{hostname: ctx.opts[:config].wedges.ingress.sandbox_domain}
    assert %{status: 302, headers: headers} = count.(1, fn -> get(ctx, "/", [html], route: apex) end)
    assert Headers.values(headers, "location") == ["https://auth.example.net/.mesh/launch"]

    # Without a cache, each bearer asks. The body waits for the answer.
    data = String.duplicate("x", 3_000_000)
    assert %{status: 200, body: body} = count.(1, fn -> get(ctx, "/echo", auth(), method: :post, body: data) end)
    assert byte_size(Jason.decode!(body)["body"]) == 3_000_000
    assert count.(1, fn -> get(ctx) end).status == 200
    for kind <- @kinds, do: open(ctx, kind, ctx.route)

    # The interstitial is a 200, and it never reaches the sandbox.
    page = put(ctx, %{interstitial_enabled: true})
    cookies = token(session(ctx, page))
    assert %{status: 200, body: body} = count.(1, fn -> get(ctx, "/", [html | cookies], route: page) end)
    assert body =~ "This sandbox serves untrusted content."
    assert count.(0, fn -> get(ctx, "/", cookies, route: page) end).status == 200

    # A parked sandbox wakes, and then its route is warm.
    parked = put(ctx, %{parked: true, owner_actor_uid: "uid-parked"})

    Stub.put_endpoint(ctx.opts[:stub], "t", "uid-parked", %{
      runtime_binding: %{actor_uid: "uid-parked", activation_id: "first-resumed", runtime_ref: "space/parked"},
      upstream_uri: ctx.upstream,
      parked: false
    })

    cookies = token(session(ctx, parked))
    assert %{status: 200, body: body} = count.(1, fn -> get(ctx, "/", cookies, route: parked) end)
    assert %{"x-mesh-target-activation-id" => "first-resumed", @target => "space/parked"} = Jason.decode!(body)["headers"]
    assert Stub.wakes(ctx.opts[:stub]) == [{"t", "uid-parked", "first"}]
    barrier(ctx)
    assert count.(0, fn -> get(ctx, "/", cookies, route: parked) end).status == 200
  end

  test "an endpoint that is due stays warm while the control plane checks it", context do
    ctx = start(context, %{endpoint_ttl_ms: 1_000, endpoint_stale_while_revalidate_ms: 20_000})

    Stub.put_endpoint(ctx.opts[:stub], "t", "uid-app", %{
      runtime_binding: %{actor_uid: "uid-app", activation_id: "first", runtime_ref: "space/app"},
      upstream_uri: ctx.upstream,
      parked: false
    })

    verified = System.system_time(:millisecond) - 5_000
    route = put(ctx, %{endpoint_name: "web", endpoint_verified_at_ms: verified})
    barrier(ctx)
    stream = open(ctx, :sse, route, session(ctx, route))

    eventually(fn ->
      {:ok, route} = RouteSync.lookup_route(route.route_id, ctx.opts)
      route.endpoint_verified_at_ms > verified
    end)

    assert get(ctx, "/", token(session(ctx, route)), route: route).status == 200
    assert asked(ctx) == 0
    # The check found the same sandbox, so the stream goes on.
    tag = stream.tag
    refute_receive {:ended, ^tag, _}, 200
  end

  test "a new policy cuts only the streams that lost an edge", context do
    ctx = start(context)
    other = put(ctx, %{owner_zone: "builder"})
    kept = for kind <- @kinds, do: open(ctx, kind, ctx.route, session(ctx, ctx.route))
    # A stream with a grant has the same rule.
    cold = for kind <- @kinds, do: open(ctx, kind, other, "b")
    before = asked(ctx)
    session = session(ctx, other)

    cut(ctx, :policy_edge, other, session, fn ->
      {:ok, _} = Policy.reload(policy(2, ["reviewer"]), server: ctx.opts[:policy])
    end)

    for %{tag: tag} <- cold, do: assert_receive({:ended, ^tag, _}, @cut_ms)
    refute_receive {:ended, _, _}, 200
    for %{pid: pid} <- kept, do: assert(Process.alive?(pid))
    assert get(ctx, "/", token(session), route: other).status == 404
    assert get(ctx, "/", token(session(ctx, ctx.route))).status == 200
    {:ok, _} = Policy.reload(policy(3), server: ctx.opts[:policy])
    barrier(ctx)
    assert get(ctx, "/", token(session), route: other).status == 200
    assert asked(ctx) == before
    assert revocations(ctx, "revoked") == 6
  end

  # ---- the limit of a line ----

  defp epoch(ctx), do: :sys.get_state(ctx.opts[:envoy_control]).epoch

  defp audience(bytes), do: ["readers" | for(n <- 1..div(bytes, 1_000), do: String.pad_leading("#{n}", 997, "g"))]

  @tag :capture_log
  test "routes above 8 MiB keep the lease, and one that is too large takes the cold path", context do
    ctx = start(context)
    routes = for _ <- 1..45, do: put(ctx, %{allow_groups: audience(200_000)})
    huge = put(ctx, %{allow_groups: audience(300_000)})
    # The next lease starts with all of them.
    :ok = EnvoyControl.expire_lease(ctx.opts[:envoy_control])
    :ok = EnvoyControl.renew_lease(ctx.opts[:envoy_control])
    leased(ctx)
    epoch = epoch(ctx)

    for route <- routes, do: assert(get(ctx, "/", token(session(ctx, route)), route: route).status == 200)
    assert asked(ctx) == 0
    assert %{status: 200, body: body} = get(ctx, "/", token(session(ctx, huge)), route: huge)
    assert Jason.decode!(body)["headers"]["x-mesh-groups"] == "readers"
    assert asked(ctx) == 1
    # The module never lost its connection.
    assert epoch(ctx) == epoch and EnvoyControl.lease_valid?(ctx.opts[:envoy_control])
  end

  @tag :capture_log
  test "a policy above 8 MiB turns the warm path off until the next one", context do
    ctx = start(context)
    session = token(session(ctx, ctx.route))
    assert get(ctx, "/", session).status == 200
    assert asked(ctx) == 0
    zones = for n <- 1..9, do: String.duplicate("#{n}", 1_000_000)
    stream = open(ctx, :sse, ctx.route, session(ctx, ctx.route))
    {:ok, _} = Policy.reload(policy(2, ["reviewer" | zones]), server: ctx.opts[:policy])
    tag = stream.tag
    assert_receive {:ended, ^tag, _}, @cut_ms
    leased(ctx)
    epoch = epoch(ctx)
    for _ <- 1..3, do: assert(get(ctx, "/", session).status == 200)
    assert asked(ctx) == 3
    assert epoch(ctx) == epoch

    {:ok, _} = Policy.reload(policy(3), server: ctx.opts[:policy])
    barrier(ctx)
    leased(ctx)
    assert get(ctx, "/", session).status == 200
    assert asked(ctx) == 3
  end

  @tag envoy: [local_rate_limit: [max_tokens: 5, tokens_per_fill: 1, fill_interval: "3600s"]]
  test "a flood gets a 429 before the module, and /metrics has it", context do
    ctx = start(context)
    session = token(session(ctx, ctx.route))
    assert for(_ <- 1..8, do: get(ctx, "/", session).status) == List.duplicate(200, 5) ++ [429, 429, 429]
    # No signature, no credential and no route changes that.
    assert get(ctx, "/", []).status == 429
    # The paths of the mesh do not count.
    assert get(ctx, "/.mesh/login", []).status == 302
    assert asked(ctx) == 0
    assert {warm(ctx, 200), warm(ctx, 429)} == {5, 4}
  end

  defp warm(ctx, status),
    do: metric(ctx, ~s(session_mesh_ingress_requests_total{mode="fast_path",status="#{status}"}))

  test "/metrics has each request once, and the time of each cut", context do
    ctx = start(context)
    session = session(ctx, ctx.route)
    {:session, cookie, _} = session
    for _ <- 1..3, do: assert(get(ctx, "/", token(session)).status == 200)
    assert get(ctx, "/", [{"cookie", cookie}], method: :post, body: "x").status == 403
    # The control plane counts these two.
    assert get(ctx).status == 200
    assert get(ctx, "/", []).status == 401
    assert {warm(ctx, 200), warm(ctx, 403), warm(ctx, 401), asked(ctx)} == {3, 1, 0, 2}

    for kind <- @kinds, do: open(ctx, kind, ctx.route, session)
    assert {warm(ctx, 200), warm(ctx, 101)} == {5, 1}
    count = fn -> metric(ctx, "session_mesh_revocation_cut_ms_count") end
    assert count.() == 0
    {:ok, _} = RouteSync.revoke_route("t", ctx.route.route_id, ctx.opts)
    eventually(fn -> count.() == 3 end)
    assert metric(ctx, ~s(session_mesh_revocation_cut_ms_bucket{le="1000"})) == 3
    assert revocations(ctx, "route") == 3
  end

  test "a lost HTTP server stops cold requests, and a lost lease stops all", context do
    ctx = start(context)
    session = token(session(ctx, ctx.route))
    assert get(ctx, "/", session).status == 200
    [id] = for {{Bandit, _} = id, _, _, _} <- Supervisor.which_children(ctx.sup), do: id
    :ok = Supervisor.terminate_child(ctx.sup, id)
    assert get(ctx, "/", session).status == 200
    assert %{status: 503, body: "unavailable"} = get(ctx)
    {http, ref} = grpc(ctx, ctx.route, "a", "/echo.Service/Call", "")
    assert [{:headers, ^ref, denied}] = for({:headers, _, _} = event <- until_done(http, ref), do: event)
    assert {"grpc-status", "14"} in denied
    :ok = EnvoyControl.expire_lease(ctx.opts[:envoy_control])
    barrier(ctx)
    assert %{status: 503, body: "lease expired"} = get(ctx, "/", session)
    :ok = EnvoyControl.renew_lease(ctx.opts[:envoy_control])
    leased(ctx)
    assert get(ctx, "/", session).status == 200
  end

  defp metric(ctx, name) do
    %{status: 200, body: body} = get(ctx, "/metrics", [], url: ctx.control)

    case Regex.run(~r/^#{Regex.escape(name)} (\d+)$/m, body) do
      [_, value] -> String.to_integer(value)
      nil -> 0
    end
  end

  defp revocations(ctx, reason),
    do: metric(ctx, ~s(session_mesh_stream_proxy_revocations_total{reason="#{reason}"}))

  test "metrics follow the streams in Envoy, and readiness follows the lease", context do
    ctx = start(context)
    control = ctx.opts[:envoy_control]
    streams = fn -> metric(ctx, "session_mesh_stream_proxy_active_streams") end
    probe = fn path -> get(ctx, path, [], url: ctx.control).status end
    assert probe.("/readyz") == 200 and streams.() == 0

    [gone | _] = for kind <- @kinds, do: open(ctx, kind, ctx.route)
    # The first data of a gRPC reader can come before its request is admitted.
    eventually(fn -> streams.() == 3 end)
    # A client that leaves is no revocation.
    Process.unlink(gone.pid)
    Process.exit(gone.pid, :kill)
    eventually(fn -> streams.() == 2 end)
    {:ok, _} = RouteSync.revoke_route("t", ctx.route.route_id, ctx.opts)
    eventually(fn -> streams.() == 0 end)
    assert revocations(ctx, "route") == 2

    route = put(ctx)
    open(ctx, :sse, route)
    put(ctx, %{route_id: route.route_id, route_epoch: 2, activation_id: "second"})
    eventually(fn -> streams.() == 0 end)
    assert revocations(ctx, "revoked") == 1

    route = put(ctx)
    open(ctx, :sse, route)
    assert metric(ctx, "session_mesh_envoy_lease_valid") == 1
    :ok = EnvoyControl.expire_lease(control)
    assert probe.("/readyz") == 503 and probe.("/healthz") == 200
    assert metric(ctx, "session_mesh_envoy_lease_valid") == 0
    assert streams.() == 0 and revocations(ctx, "lease_expired") == 1
    :ok = EnvoyControl.renew_lease(control)
    eventually(fn -> probe.("/readyz") == 200 end)

    # Envoy cuts this one by itself and reports it to the next control plane.
    open(ctx, :sse, route)
    Process.exit(Process.whereis(control), :kill)
    eventually(fn -> revocations(ctx, "lease_expired") == 2 end)
    eventually(fn -> probe.("/readyz") == 200 end)
    assert streams.() == 0
    assert {revocations(ctx, "route"), revocations(ctx, "revoked")} == {2, 1}
  end

  test "a stream ends when nobody renews its lease", context do
    ctx = start(context, %{lease_ttl_ms: 1_500})
    stream = open(ctx, :sse, ctx.route)
    # The heartbeat keeps it longer than one TTL.
    refute_receive {:ended, _, _}, 2_500
    # A blocked route authority answers no heartbeat, and this process lives on.
    :ok = :sys.suspend(ctx.opts[:route_sync])
    tag = stream.tag
    assert_receive {:ended, ^tag, _}, 1_500 + @cut_ms
    assert get(ctx).status == 503
    :ok = :sys.resume(ctx.opts[:route_sync])
  end

  # ---- meter ----

  test "the meter admits a charge handle only while its Envoy stream is open", context do
    ctx = start(context)
    opts = ctx.opts
    # The configured ledger is a gRPC service. Put the ledger of the unit tests there.
    :ok = Supervisor.terminate_child(opts[:opt_in_sup], :meter)
    ledger = start_supervised!({Ledger, 100_000})
    start_supervised!({Outbox, name: opts[:meter_outbox], data_dir: Path.join(ctx.dir, "outbox")})

    start_supervised!(
      {Broker,
       name: opts[:meter_broker],
       holder_id: "pod",
       outbox: opts[:meter_outbox],
       keys_server: opts[:keys_server],
       metrics_table: opts[:metrics_table],
       bucket_pct: 10,
       adapter: Ledger,
       adapter_opts: [ledger: ledger]}
    )

    Stub.put_token(opts[:stub], "edge.jwt.sig", TestSupport.principal("edge", "edge"))

    admit = fn handle, id ->
      body = %{
        charge_handle: handle,
        actor_uid: "uid-app",
        activation_id: "uid-app",
        session_id: "session",
        trace_id: "trace-1",
        unit_kind: "provider_cash_exposure",
        estimated_units: 1_000,
        request_id: id,
        cost_basis: %{model: "vendor/model", credential_source: "gateway"},
        ttl_seconds: 3_600
      }

      headers = [{"authorization", "Bearer edge.jwt.sig"}, {"content-type", "application/json"}]
      request = Finch.build(:post, ctx.control <> "/.mesh/meter/admit", headers, Jason.encode!(body))
      response = Finch.request!(request, ctx.client)
      {response.status, Jason.decode!(response.body)}
    end

    handle = fn stream ->
      [_, handle] = Regex.run(~r/data: ([A-Za-z0-9_-]{32})\n/, stream.first)
      handle
    end

    # The control plane did not see this request, and it knows the stream.
    warm = open(ctx, :sse, ctx.route, session(ctx, ctx.route, "b"))
    assert asked(ctx) == 0
    assert {200, %{"allowed" => true}} = admit.(handle.(warm), "warm-1")
    assert {:ok, %{principal: %{actor_id: "b"}}} = StreamProxy.lookup_charge_handle(handle.(warm), opts)

    closed = open(ctx, :sse, ctx.route)
    assert {200, %{"allowed" => true}} = admit.(handle.(closed), "open-1")
    # The answer names the user of the stream and not the caller.
    assert {:ok, %{principal: %{actor_id: "a"}}} =
             StreamProxy.lookup_charge_handle(handle.(closed), opts)

    refused = {403, %{"error" => "invalid_charge_handle"}}
    assert {403, %{"error" => "invalid_charge_handle"}} = admit.("unknown", "open-2")

    # The client goes away.
    Process.unlink(closed.pid)
    Process.exit(closed.pid, :kill)
    eventually(fn -> StreamProxy.lookup_charge_handle(handle.(closed), opts) == :error end)
    assert {403, %{"error" => "invalid_charge_handle"}} = admit.(handle.(closed), "closed-1")

    # The mesh cuts it. The next admission already sees that.
    cut = open(ctx, :sse, ctx.route)
    assert {200, _} = admit.(handle.(cut), "cut-1")
    {:ok, _} = RouteSync.revoke_route("t", ctx.route.route_id, opts)
    assert {status, %{"error" => error}} = admit.(handle.(cut), "cut-2")
    assert {status, %{"error" => error}} == refused
    assert {403, _} = admit.(handle.(warm), "warm-2")
    for tag <- [cut.tag, warm.tag], do: assert_receive({:ended, ^tag, _}, @cut_ms)
  end

  # ---- shared router with mTLS ----

  # The key type of a pod certificate in the chart.
  @p384 [key: {:namedCurve, :secp384r1}, digest: :sha384]
  @router "router.example.test"

  defp issue(root, name) do
    san = {:Extension, {2, 5, 29, 17}, false, [dNSName: String.to_charlist(name)]}
    leaf = :public_key.pkix_test_data(%{root: root, peer: [extensions: [san]] ++ @p384})
    cert = sign(leaf[:cert], root.key)
    {type, der} = leaf[:key]
    pkcs8 = :public_key.pem_entry_encode(:PrivateKeyInfo, :public_key.der_decode(type, der))
    %{key: leaf[:key], der: cert, bundle: [pkcs8, {:Certificate, cert, :not_encrypted}]}
  end

  # public_key puts the curve in the signature algorithm of its test data. RFC 5758
  # allows no parameters there, and Envoy refuses the signature.
  defp sign(der, key) do
    {:OTPCertificate, tbs, {record, algorithm, _}, _} = :public_key.pkix_decode_cert(der, :otp)
    :public_key.pkix_sign(put_elem(tbs, 3, {record, algorithm, :asn1_NOVALUE}), key)
  end

  # A mounted Secret changes by a rename in its directory.
  defp write_pem(dir, name, entries) do
    next = Path.join([dir, "..", name <> ".next"])
    File.write!(next, :public_key.pem_encode(entries))
    File.rename!(next, Path.join(dir, name))
  end

  defp tls(server_name \\ @router) do
    files = Path.join(Mesh.EnvoyModuleFake.dir(), "tls")
    File.mkdir_p!(files)
    root = :public_key.pkix_test_root_cert(~c"Mesh Test CA", @p384)
    server = issue(root, server_name)
    client = issue(root, "mesh.example.test")
    write_pem(files, "ca.crt", [{:Certificate, root.cert, :not_encrypted}])
    write_pem(files, "bundle.pem", client.bundle)

    ingress = %{
      envoy_module: %{upstream_cluster_address: "127.0.0.1"},
      upstream_tls: %{
        ca_file: Path.join(files, "ca.crt"),
        cert_file: Path.join(files, "bundle.pem"),
        server_name: @router
      }
    }

    transport = [
      cert: server.der,
      key: server.key,
      cacerts: [root.cert],
      verify: :verify_peer,
      fail_if_no_peer_cert: true,
      log_level: :none
    ]

    upstream = [scheme: :https, thousand_island_options: [transport_options: transport]]
    %{files: files, root: root, client: client, ingress: ingress, upstream: upstream}
  end

  test "a shared router gets mTLS, HTTP/2, the target and rotated certificates", context do
    %{client: %{der: first}} = tls = tls()
    ctx = start(context, tls.ingress, tls.upstream)
    # The route names the router by its URL, and Envoy has its own address for it.
    route = put(ctx, %{upstream_url: "https://router.example.test"})
    host = route.hostname
    assert %{status: 200} = get(ctx, "/one", [{@target, "other/victim"} | auth()], route: route)
    assert_receive {:upstream, "/one", :"HTTP/2", headers, ^first}, 1_000
    assert Headers.values(headers, @target) == ["space/app"]
    assert Headers.values(headers, ":authority") == [host]
    open(ctx, :grpc, route)
    open(ctx, :websocket, route)
    assert_receive {:upstream, "/ws", :"HTTP/1.1", headers, ^first}, 1_000
    assert Headers.values(headers, @target) == ["space/app"]

    # Each WebSocket has its own connection, so it shows the current certificate.
    %{der: second, bundle: bundle} = issue(tls.root, "mesh.example.test")
    write_pem(tls.files, "bundle.pem", bundle)

    eventually(fn ->
      other = put(ctx, %{upstream_url: "https://router.example.test"})
      open(ctx, :websocket, other)
      assert_receive {:upstream, "/ws", _, _, cert}, 1_000
      cert == second
    end)

    # A route without TLS never uses this cluster.
    plain = put(ctx, %{upstream_url: "http://router.example.test"})
    assert %{status: 502} = get(ctx, "/two", auth(), route: plain)
    refute_received {:upstream, "/two", _, _, _}
  end

  test "a router with the certificate of another name gets no request", context do
    tls = tls("other.example.test")
    ctx = start(context, tls.ingress, tls.upstream)
    route = put(ctx, %{upstream_url: "https://router.example.test"})
    assert %{status: 503, body: error} = get(ctx, "/one", auth(), route: route)
    assert error =~ "SAN matcher, certificate SANs are [other.example.test]"
    refute_received {:upstream, _, _, _, _}
  end
end
