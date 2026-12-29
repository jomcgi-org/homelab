defmodule Mesh.Ingress.EnvoyControlTest do
  # The async tests have short leases, so do not add load to them.
  use ExUnit.Case
  import Mesh.EnvoyModuleFake
  alias Mesh.{Config, Policy, RouteSync, Router, StreamProxy, TestSupport}
  alias Mesh.Ingress.{EnvoyControl, Headers, Hostname}

  @csp "frame-ancestors 'none'"

  defp start(context, ingress \\ %{}, extra \\ []) do
    path = Path.join(dir(), "control.sock")
    # The tests of the warm path turn it on.
    module = Map.merge(%{enabled: true, control_socket: path, fast_path: false}, ingress[:envoy_module] || %{})
    ingress = ingress |> Map.merge(%{enabled: true, auth_host: "auth.example.net"}) |> Map.put(:envoy_module, module)
    {:ok, config} = Config.validate(%{wedges: %{ingress: ingress}, http: %{enabled: false}})

    opts =
      Mesh.Supervisor.names(Module.concat(__MODULE__, "T#{:erlang.phash2(context.test)}")) ++
        [config: config, initial_policy: TestSupport.policy(), rate_limit: 10_000] ++ extra

    sup = start_supervised!({Mesh.Supervisor, opts})
    ctx = %{opts: opts, sup: sup, path: path, principal: TestSupport.principal("a", "client")}
    Mesh.Adapter.Stub.put_token(opts[:stub], "a", ctx.principal)
    Map.put(ctx, :route, put(ctx))
  end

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
      upstream_url: "http://127.0.0.1:8099",
      interstitial_enabled: false
    }

    {:ok, route} = RouteSync.put_route(Map.merge(route, change), ctx.opts)
    route
  end

  defp request(route), do: %{method: "GET", host: route.hostname, path: "/a"}

  defp mint(ctx, route \\ nil) do
    route = route || ctx.route

    decision = %{
      route: route,
      principal: ctx.principal,
      set_headers: [{"x-mesh-charge-handle", "handle-1"}],
      response_headers: [{"content-security-policy", @csp}]
    }

    EnvoyControl.mint_grant(request(route), decision, ctx.opts)
  end

  defp stream(ctx, change \\ %{}) do
    Map.merge(
      %{
        tenant_id: "t",
        route_id: ctx.route.route_id,
        route_epoch: ctx.route.route_epoch,
        owner_actor_uid: "uid-app",
        activation_id: "first",
        runtime_ref: "space/app",
        actor_id: "a",
        actor_uid: "uid-a",
        zone: "client",
        expires_at_ms: System.system_time(:millisecond) + 60_000,
        stream_id: 12
      },
      change
    )
  end

  test "a hello gets a key and a lease, and a grant has the signed fields", context do
    ctx = start(context)
    assert Bitwise.band(File.stat!(ctx.path).mode, 0o777) == 0o600
    assert mint(ctx) == :expired
    refute EnvoyControl.lease_valid?(ctx.opts[:envoy_control])

    lease = leased(fake = connect(ctx.path))
    assert byte_size(lease.key) == 32 and lease.ttl in 15_000..20_000
    before = :os.system_time(:millisecond)
    assert {:ok, grant} = mint(ctx)
    assert %{"type" => "lookup_handle"} = next(fake)
    payload = verify!(grant, lease)
    assert payload["exp_ms"] - before in 5_000..5_500

    assert Map.drop(payload, ~w(kid jti exp_ms epoch principal)) == %{
             "method" => "GET",
             "host" => ctx.route.hostname,
             "path" => "/a",
             "route_id" => ctx.route.route_id,
             "route_epoch" => ctx.route.route_epoch,
             "tenant_id" => "t",
             "owner_actor_uid" => "uid-app",
             "activation_id" => "first",
             "runtime_ref" => "space/app",
             "charge_handle" => "handle-1",
             "upstream" => %{
               "mode" => "original_dst",
               "addr" => "127.0.0.1:8099",
               "host" => ctx.route.hostname
             },
             "csp" => @csp,
             "challenge" => nil
           }

    assert payload["principal"] == %{
             "actor_id" => "a",
             "actor_uid" => "uid-a",
             "zone" => "client",
             "expires_at_ms" => DateTime.to_unix(ctx.principal.expires_at, :millisecond)
           }

    # The next grant of the route asks the module nothing, and it is another one.
    assert {:ok, second} = mint(ctx)
    assert verify!(second, lease)["jti"] != payload["jti"]
    refute_received {:control, _, _}

    denial = %{status: 200, headers: [{"Content-Type", "text/html"}], body: "<p>é</p>"}
    assert {:ok, grant} = EnvoyControl.mint_challenge(request(ctx.route), denial, ctx.opts)

    assert verify!(grant, lease)["challenge"] == %{
             "status" => 200,
             "headers" => [["content-type", "text/html"]],
             "body" => "<p>é</p>"
           }

    invalid = %{request(ctx.route) | path: <<"/", 255>>}
    assert EnvoyControl.mint_challenge(invalid, denial, ctx.opts) == :invalid
  end

  test "the grant selects a shared router or the address of the sandbox", context do
    router = %{envoy_module: %{upstream_cluster_address: "router.example"}}
    ctx = start(context, router)
    lease = leased(connect(ctx.path))
    upstream = fn change ->
      {:ok, grant} = mint(ctx, put(ctx, change))
      verify!(grant, lease)["upstream"]
    end

    assert %{"mode" => "cluster", "addr" => nil, "host" => host} = upstream.(%{})
    assert host =~ "mesh.localhost"
    # The module answers 502 to these. The Envoy route has no TLS and no prefix.
    refused = %{"mode" => "original_dst", "addr" => nil, "host" => nil}
    assert upstream.(%{upstream_url: "https://router.example"}) == refused
    assert upstream.(%{upstream_url: "http://router.example/prefix"}) == refused
  end

  test "a name resolves, and a plaintext route never uses the TLS cluster", context do
    ctx = start(context)
    lease = leased(connect(ctx.path))
    upstream = fn url ->
      {:ok, grant} = mint(ctx, put(ctx, %{upstream_url: url}))
      verify!(grant, lease)["upstream"]["addr"]
    end

    assert upstream.("http://localhost:81") in ["127.0.0.1:81", "[::1]:81"]
    assert upstream.("http://[::1]:81/") == "[::1]:81"
    assert upstream.("http://no-such-name.invalid:81") == nil
    assert upstream.("https://127.0.0.1:81") == nil
  end

  test "each revocation cuts its own streams, and a new policy cuts all", context do
    ctx = start(context)
    fake = connect(ctx.path)
    lease = leased(fake)
    assert {:ok, _} = mint(ctx)
    assert %{"type" => "lookup_handle"} = next(fake)

    # A new activation. The cut comes before the question that admits the grant.
    changed = put(ctx, %{route_id: ctx.route.route_id, route_epoch: 2, activation_id: "second"})
    assert mint(ctx) == :revoked
    assert {:ok, grant} = mint(ctx, changed)
    assert verify!(grant, lease)["activation_id"] == "second"
    id = ctx.route.route_id
    assert %{"type" => "cut", "scope" => "route", "route_id" => ^id} = next(fake)
    assert %{"type" => "lookup_handle"} = next(fake)
    # The message of RouteSync finds the row of the new grant and cuts nothing.
    refute_receive {:control, _, _}, 50

    {:ok, _} = Policy.reload(%{TestSupport.policy() | version: 2}, server: ctx.opts[:policy])
    assert %{"type" => "cut", "scope" => "all", "reason" => "policy_reload"} = next(fake)
    assert {:ok, _} = mint(ctx, changed)
    assert %{"type" => "lookup_handle"} = next(fake)

    {:ok, _} = RouteSync.revoke_principal("t", "uid-z", ctx.opts)

    assert %{"scope" => "principal", "tenant_id" => "t", "actor_uid" => "uid-z"} =
             next_cut(fake)

    assert {:ok, _} = mint(ctx, changed)
    {:ok, _} = RouteSync.revoke_route("t", id, ctx.opts)
    assert %{"scope" => "route", "tenant_id" => "t", "route_id" => ^id} = next_cut(fake)
    assert mint(ctx, changed) == :revoked
    other = put(ctx)
    assert {:ok, _} = mint(ctx, other)
    {:ok, _} = RouteSync.kill_tenant("t", ctx.opts)
    assert %{"scope" => "tenant", "tenant_id" => "t"} = next_cut(fake, "tenant")
    assert mint(ctx, other) == :revoked
  end

  defp next_cut(fake, scope \\ nil) do
    case next(fake) do
      %{"type" => "cut", "scope" => got} = cut when scope in [nil, got] -> cut
      _ -> next_cut(fake, scope)
    end
  end

  test "a grant waits until the module applied the cuts from before it", context do
    ctx = start(context)
    fake = connect(ctx.path)
    lease = leased(fake)
    assert {:ok, _} = mint(ctx)
    next(fake)
    answer(fake, false)
    changed = put(ctx, %{route_id: ctx.route.route_id, route_epoch: 2, activation_id: "second"})
    tasks = for _ <- 1..3, do: Task.async(fn -> mint(ctx, changed) end)
    assert %{"type" => "cut"} = next(fake)
    assert %{"type" => "lookup_handle", "req_id" => id} = next(fake)
    # One question is enough for all.
    refute_receive {:control, _, _}, 100
    assert Enum.all?(tasks, &(Task.yield(&1, 0) == nil))
    applied = :os.system_time(:millisecond)
    raw(fake, Jason.encode!(%{type: "handle_result", req_id: id, open: false}) <> "\n")

    for task <- tasks do
      assert {:ok, grant} = Task.await(task)
      assert verify!(grant, lease)["exp_ms"] > applied + 5_000
    end
  end

  test "the lease follows the authority, and each new lease has a higher epoch", context do
    ctx = start(context, %{lease_ttl_ms: 600})
    server = ctx.opts[:envoy_control]
    fake = connect(ctx.path)
    first = leased(fake)
    # The heartbeat extends the same epoch.
    for _ <- 1..4 do
      assert %{"type" => "lease", "epoch" => epoch, "ttl_ms" => ttl} = next(fake)
      assert epoch == first.epoch and ttl in 1..600
    end

    assert EnvoyControl.lease_valid?(server)
    :ok = EnvoyControl.expire_lease(server)
    assert next_type(fake, "expire")
    assert mint(ctx) == :expired
    refute EnvoyControl.lease_valid?(server)
    :ok = EnvoyControl.renew_lease(server)
    second = leased(fake)
    assert second.epoch > first.epoch and second.key != first.key

    # A lost connection ends the lease here too, and the next one gets its own.
    third_fake = connect(ctx.path)
    assert next_type(fake, :closed)
    third = leased(third_fake)
    assert third.epoch > second.epoch and third.key != second.key

    # The authority dies, so Envoy must not wait for the end of the TTL.
    route_sync = Process.whereis(ctx.opts[:route_sync])
    Process.exit(route_sync, :kill)
    assert next_type(third_fake, "expire")
    assert next_type(third_fake, :closed)
  end

  defp next_type(fake, :closed), do: next(fake) == :closed || next_type(fake, :closed)

  defp next_type(fake, type) do
    case next(fake) do
      %{"type" => ^type} -> true
      _ -> next_type(fake, type)
    end
  end

  test "a module that refuses the epoch gets one far above it", context do
    ctx = start(context)
    # The module closes the connection when the epoch is not new to it.
    fake = connect(ctx.path, answer: false)
    first = leased(fake)
    Process.unlink(fake.pid)
    Process.exit(fake.pid, :kill)
    second = leased(connect(ctx.path))
    assert second.epoch - first.epoch >= 3_600_000_000
  end

  defp http(ctx, path), do: Router.call(Plug.Test.conn(:get, path), Router.init(ctx.opts))
  defp ready(ctx), do: http(ctx, "/readyz").status

  defp disconnect(fake) do
    Process.unlink(fake.pid)
    Process.exit(fake.pid, :kill)
  end

  test "a pod is ready only while Envoy has a lease, and always alive", context do
    ctx = start(context, %{lease_ttl_ms: 600})

    lost = fn ->
      wait(fn -> ready(ctx) == 503 end)
      conn = http(ctx, "/readyz")
      assert Jason.decode!(conn.resp_body) == %{"status" => "lease_unavailable"}
      assert http(ctx, "/healthz").status == 200
    end

    # Envoy did not connect yet. A connection without a hello gets no lease.
    assert ready(ctx) == 503
    lost.()
    silent = connect(ctx.path, hello: false)
    lost.()
    disconnect(silent)
    fake = connect(ctx.path)
    wait(fn -> ready(ctx) == 200 end)

    # The authority does not answer, so the lease lapses.
    :ok = :sys.suspend(ctx.opts[:route_sync])
    lost.()
    :ok = :sys.resume(ctx.opts[:route_sync])
    wait(fn -> ready(ctx) == 200 end)

    disconnect(fake)
    lost.()
    connect(ctx.path)
    wait(fn -> ready(ctx) == 200 end)

    # Without the process, nobody knows the lease.
    assert ready(%{ctx | opts: Keyword.put(ctx.opts, :envoy_control, :nobody)}) == 503
    :ok = Mesh.Cluster.set_draining(true, ctx.opts[:cluster])
    assert %{status: 503, resp_body: body} = http(ctx, "/readyz")
    assert Jason.decode!(body) == %{"status" => "draining"}
  end

  test "without the module, no lease decides about readiness", context do
    ctx = start(context, %{envoy_module: %{enabled: false}})
    assert ready(ctx) == 200
    assert metric(ctx, "session_mesh_stream_proxy_active_streams") == "0"
    assert metric(ctx, "session_mesh_envoy_lease_valid") == nil
    :ok = Mesh.Cluster.set_draining(true, ctx.opts[:cluster])
    assert ready(ctx) == 503
  end

  defp metric(ctx, name) do
    case Regex.run(~r/^#{Regex.escape(name)} (\S+)$/m, http(ctx, "/metrics").resp_body) do
      [_, value] -> value
      nil -> nil
    end
  end

  test "/metrics has the streams and the cuts that the module reports", context do
    ctx = start(context)
    streams = "session_mesh_stream_proxy_active_streams"
    cuts = &metric(ctx, ~s(session_mesh_stream_proxy_revocations_total{reason="#{&1}"}))
    assert metric(ctx, streams) == "0"
    assert metric(ctx, "session_mesh_envoy_lease_valid") == "0"

    fake = connect(ctx.path)
    wait(fn -> metric(ctx, "session_mesh_envoy_lease_valid") == "1" end)
    stats(fake, 3, %{})
    assert metric(ctx, streams) == "3"
    assert cuts.("route") == nil

    reasons = %{route: 2, route_changed: 1, policy_reload: 3, lease_expired: 4, unheard_of: 1}
    stats(fake, 2, reasons)
    stats(fake, 1, %{route: 1})
    assert metric(ctx, streams) == "1"
    # The labels are those of Mesh.StreamProxy.
    assert Enum.map(~w(route revoked lease_expired other), cuts) == ~w(3 4 4 1)

    # The scrape asks for what the module did not report yet.
    stats(fake, 0, %{expired: 1}, :asked)
    body = http(ctx, "/metrics").resp_body
    assert body =~ "\n#{streams} 0\n"
    assert body =~ ~s(session_mesh_stream_proxy_revocations_total{reason="expired"} 1\n)

    # Numbers that nobody can read end no stream.
    raw(fake, ~s({"type":"stats","active_streams":-1,"cuts":{}}\n{"type":"stats"}\n))
    stats(fake, 5, %{route: "many"})
    assert metric(ctx, streams) == "5"
    assert cuts.("route") == "3"
    assert EnvoyControl.lease_valid?(ctx.opts[:envoy_control])

    # A silent module leaves the last number, and a lost one has no streams.
    answer(fake, false)
    assert EnvoyControl.active_stream_count(ctx.opts[:envoy_control]) == 5
    disconnect(fake)
    wait(fn -> metric(ctx, "session_mesh_envoy_lease_valid") == "0" end)
    assert metric(ctx, streams) == "0"
  end

  test "/metrics has the warm requests and the time of each cut", context do
    ctx = start(context)
    fake = connect(ctx.path)
    wait(fn -> metric(ctx, "session_mesh_envoy_lease_valid") == "1" end)
    requests = &metric(ctx, ~s(session_mesh_ingress_requests_total{mode="fast_path",status="#{&1}"}))
    report = fn fields -> raw(fake, Jason.encode!(Map.merge(%{type: "stats", active_streams: 0, cuts: %{}}, fields)) <> "\n") end

    report.(%{cuts: %{route: 2}, warm_requests: %{"200" => 7, "429" => 2, "503" => 1}, cut_ms: [0, 40]})
    # The end of a cut can come after its count.
    report.(%{warm_requests: %{"200" => 1}, cut_ms: [20_000]})
    # Numbers that nobody can read change nothing.
    report.(%{warm_requests: %{"200" => -1, "404" => "many"}, cut_ms: [-1, "slow", nil]})
    report.(%{warm_requests: [], cut_ms: %{}})
    assert Enum.map(~w(200 429 503 404), requests) == ["8", "2", "1", nil]
    body = http(ctx, "/metrics").resp_body

    for {le, count} <- [{"10", 1}, {"50", 2}, {"15000", 2}, {"30000", 3}],
        do: assert(body =~ ~s(session_mesh_revocation_cut_ms_bucket{le="#{le}"} #{count}\n))

    # The time of a cut does not count the cut again.
    assert Regex.scan(~r/^session_mesh_stream_proxy_revocations_total\{.*$/m, body) ==
             [[~s(session_mesh_stream_proxy_revocations_total{reason="route"} 2)]]
  end

  test "bad messages end the connection, and a stale socket file is no obstacle", context do
    ctx = start(context)

    for line <- ["no json\n", ~s({"type":"hello","v":2}\n), ~s({"type":"handle_result"}\n)] do
      fake = connect(ctx.path, hello: false)
      raw(fake, line)
      assert next(fake) == :closed
    end

    leased(fake = connect(ctx.path))
    raw(fake, ~s({"type":"hello","v":1}\n))
    assert next(fake) == :closed

    # The kill leaves the file behind, and the supervisor starts a successor.
    # Wait for init/1 to finish replacing the socket file, not just registration.
    old = Process.whereis(ctx.opts[:envoy_control])
    Process.exit(old, :kill)
    assert File.exists?(ctx.path)

    wait(fn ->
      case Process.whereis(ctx.opts[:envoy_control]) do
        pid when is_pid(pid) and pid != old ->
          try do
            EnvoyControl.lease_valid?(pid) == false
          catch
            :exit, _ -> false
          end

        _ ->
          false
      end
    end)

    assert leased(connect(ctx.path)).epoch > 0
    :ok = stop_supervised(Mesh.Supervisor)
    refute File.exists?(ctx.path)
    assert catch_exit(mint(ctx))
  end

  defp wait(fun, tries \\ 100) do
    cond do
      fun.() -> :ok
      tries == 0 -> flunk("timeout")
      true -> Process.sleep(20) && wait(fun, tries - 1)
    end
  end

  test "a charge handle names its owner only while everything is current", context do
    ctx = start(context)
    fake = connect(ctx.path)
    leased(fake)
    open(fake, "h", stream(ctx))
    # StreamProxy asks for it, on this node and for a peer.
    for lookup <- [&StreamProxy.lookup_charge_handle/2, &EnvoyControl.lookup_charge_handle/2] do
      assert {:ok, found} = lookup.("h", ctx.opts)
      assert found.stream_id == 12
      assert %{tenant_id: "t", actor_id: "a", zone: "client", groups: []} = found.principal
      assert Mesh.Principal.actor_uid(found.principal) == "uid-a"
      assert found.route.runtime_ref == "space/app" and found.route.activation_id == "first"
      assert lookup.("other", ctx.opts) == :error
    end

    for handle <- ["", String.duplicate("h", 129), <<255>>, nil],
        do: assert(EnvoyControl.lookup_charge_handle(handle, ctx.opts) == :error)

    for change <- [
          %{expires_at_ms: System.system_time(:millisecond) - 1},
          %{tenant_id: "other"},
          %{route_epoch: 9},
          %{activation_id: "second"},
          %{owner_actor_uid: "uid-other"},
          %{runtime_ref: nil},
          %{route_id: Hostname.mint_route_id()},
          %{zone: "stranger"}
        ] do
      open(fake, "bad", stream(ctx, change))
      assert EnvoyControl.lookup_charge_handle("bad", ctx.opts) == :error
    end

    {:ok, _} = RouteSync.revoke_principal("t", "uid-a", ctx.opts)
    assert StreamProxy.lookup_charge_handle("h", ctx.opts) == :error
    # Nobody answers, and the caller gets an error in bounded time.
    answer(fake, false)
    assert EnvoyControl.lookup_charge_handle("h", ctx.opts) == :error
    :ok = EnvoyControl.expire_lease(ctx.opts[:envoy_control])
    answer(fake, true)
    open(fake, "z", stream(ctx, %{actor_uid: "uid-z"}))
    assert EnvoyControl.lookup_charge_handle("z", ctx.opts) == :error
  end

  test "ext_authz returns the grant and tells Envoy which headers to remove", context do
    ctx = start(context)
    lease = leased(connect(ctx.path))

    check = fn headers ->
      conn = Plug.Test.conn(:get, "/.mesh/ext_authz/a?b=c")

      [{"x-mesh-authorization", "Bearer a"} | headers]
      |> Enum.reduce(conn, fn {name, value}, conn -> Plug.Conn.put_req_header(conn, name, value) end)
      |> Map.put(:host, ctx.route.hostname)
      |> Router.call(Router.init(ctx.opts))
    end

    conn = check.([{"cookie", "__Host-mesh-session=x"}])
    assert conn.status == 200
    [grant] = Headers.values(conn.resp_headers, "x-mesh-envoy-grant")
    payload = verify!(grant, lease)
    assert payload["path"] == "/a" and payload["host"] == ctx.route.hostname
    assert Headers.values(conn.resp_headers, "x-mesh-charge-handle") == [payload["charge_handle"]]
    assert [_] = Headers.values(conn.resp_headers, "x-mesh-user")
    assert Headers.values(conn.resp_headers, "x-envoy-auth-headers-to-remove") == ["x-mesh-authorization"]

    # The module strips the cookies from the original fields, so it gets no text
    # that Envoy joined.
    for cookie <- ["__Host-mesh-session=x", "app=1; __Host-mesh-session=x", "__Host-mesh-session=x,app=1"] do
      conn = check.([{"cookie", cookie}])
      assert conn.status == 200
      assert Headers.values(conn.resp_headers, "cookie") == []
      assert Headers.values(conn.resp_headers, "x-envoy-auth-headers-to-remove") == ["x-mesh-authorization"]
    end

    :ok = EnvoyControl.expire_lease(ctx.opts[:envoy_control])
    assert %{status: 503, resp_body: "lease expired"} = check.([])
  end

  # ---- facts for the warm path ----

  @warm %{fast_path: true}

  # The messages from the key to the lease.
  defp facts(fake, messages \\ []) do
    case next(fake) do
      %{"type" => "lease"} -> Enum.reverse(messages)
      message -> facts(fake, [message | messages])
    end
  end

  defp types(messages), do: Enum.map(messages, & &1["type"])

  defp warm(context, ingress \\ %{}) do
    ctx = start(context, Map.put(ingress, :envoy_module, @warm))
    fake = connect(ctx.path)
    facts = facts(fake)
    assert %{"type" => "lookup_handle"} = next(fake)
    Map.merge(ctx, %{fake: fake, facts: facts})
  end

  test "the facts come before the lease, on each connection", context do
    ctx = start(context, %{envoy_module: @warm})
    {:ok, _} = RouteSync.revoke_principal("t", "uid-z", ctx.opts)
    fake = connect(ctx.path)
    order = ~w(grant_key fast_path_config jwks policy tombstone route_snapshot)
    facts = facts(fake)
    assert types(facts) == order
    id = ctx.route.route_id

    assert %{"routes" => [%{"route_id" => ^id, "upstream_addr" => "127.0.0.1:8099", "endpoint_expires_at_ms" => nil}]} =
             List.last(facts)

    assert %{"caller_cache_ttl_ms" => 0, "caller_cache_key_b64" => nil, "upstream_mode" => "original_dst"} =
             Enum.at(facts, 1)

    assert types(facts(connect(ctx.path))) == order

    # The module checks a cold request against its own policy too.
    server = ctx.opts[:envoy_control]
    :ok = EnvoyControl.expire_lease(server)
    :ok = EnvoyControl.renew_lease(server)
    fake = connect(ctx.path)
    [%{"kid" => kid, "key_b64" => key} | _] = facts(fake)
    {:ok, grant} = mint(ctx)
    [signed, _] = String.split(grant, ".")
    payload = signed |> Base.url_decode64!(padding: false) |> Jason.decode!()
    assert payload["owner_zone"] == "reviewer" and payload["kid"] == kid and byte_size(key) == 44
  end

  test "each change of a route reaches the module, and an old stream ends in between", context do
    %{fake: fake} = ctx = warm(context)
    id = ctx.route.route_id
    put(ctx, %{route_id: id, route_epoch: 2, activation_id: "second"})
    assert %{"type" => "route_delete", "route_id" => ^id} = next(fake)
    assert %{"type" => "cut", "scope" => "route", "route_id" => ^id, "reason" => "route_changed"} = next(fake)
    assert %{"type" => "route_upsert", "route" => %{"route_id" => ^id, "activation_id" => "second"}} = next(fake)

    # Envoy cannot serve these. The name takes the cold path, which resolves it.
    put(ctx, %{upstream_url: "http://127.0.0.1:81/path"})
    put(ctx, %{upstream_url: "https://127.0.0.1:81"})
    named = put(ctx, %{upstream_url: "http://sandbox.example.net"}).route_id
    assert %{"route" => %{"route_id" => ^named, "upstream_addr" => nil}} = next(fake)
    six = put(ctx, %{upstream_url: "http://[::1]:81"}).route_id
    assert %{"route" => %{"route_id" => ^six, "upstream_addr" => "[::1]:81"}} = next(fake)

    {:ok, _} = RouteSync.revoke_principal("t", "uid-z", ctx.opts)
    assert %{"type" => "tombstone", "kind" => "principal"} = stone = next(fake)
    assert %{"tenant_id" => "t", "actor_uid" => "uid-z", "expires_at_ms" => expiry} = stone
    assert expiry > System.system_time(:millisecond)
    {:ok, _} = RouteSync.revoke_route("t", id, ctx.opts)
    assert %{"type" => "tombstone", "kind" => "route", "tenant_id" => "t", "route_id" => ^id} = next(fake)
    {:ok, _} = RouteSync.kill_tenant("t", ctx.opts)
    assert %{"type" => "tombstone", "kind" => "tenant", "tenant_id" => "t"} = next(fake)
    # A tombstone is also the cut, and the full check of the next second finds nothing.
    Process.sleep(1_200)
    {:messages, late} = Process.info(self(), :messages)
    assert for({:control, _, %{"type" => type}} <- late, type not in ["lookup_handle", "lease"], do: type) == []
  end

  test "the module never gets a route of a managed zone without an audience", context do
    app = %{owner_zone: "apps"}

    ctx =
      start(context, %{
        envoy_module: @warm,
        route_id_format: :words,
        app_routes: %{enabled: true, managed_zones: %{"bridge" => ["apps"]}}
      })

    hidden = put(ctx, app)
    open = put(ctx, Map.put(app, :allow_groups, ["one"])).route_id

    # A peer sends one too.
    peer = %{hidden | route_id: Hostname.mint_route_id()} |> Map.drop([:hostname, :owner_incarnation, :seq])
    :ok = RouteSync.merge_remote_snapshot("peer", 1, [peer], [], ctx.opts)
    assert RouteSync.route_id_taken?(peer.route_id, ctx.opts)

    fake = connect(ctx.path)
    %{"type" => "route_snapshot", "routes" => routes} = List.last(facts(fake))
    assert Enum.sort(Enum.map(routes, & &1["route_id"])) == Enum.sort([ctx.route.route_id, open])
    assert %{"type" => "lookup_handle"} = next(fake)

    # The cold path gives no grant for it.
    assert mint(ctx, hidden) == :revoked

    # New ones do not reach the module, so the next message is of the last route.
    put(ctx, app)
    late = %{peer | route_id: Hostname.mint_route_id()}
    :ok = RouteSync.merge_remote_snapshot("peer", 2, [late], [], ctx.opts)
    id = put(ctx, Map.put(app, :allow_groups, ["one"])).route_id
    assert %{"type" => "route_upsert", "route" => %{"route_id" => ^id}} = next(fake)

    # A route that loses its audience goes away, and its streams end.
    put(ctx, Map.merge(app, %{route_id: id, route_epoch: 2}))
    assert %{"type" => "route_delete", "route_id" => ^id} = next(fake)
    assert %{"type" => "cut", "scope" => "route", "route_id" => ^id} = next(fake)
    put(ctx, Map.merge(app, %{route_id: id, route_epoch: 3, allow_groups: ["two"]}))
    assert %{"type" => "route_upsert", "route" => %{"allow_groups" => ["two"]}} = next(fake)
  end

  # A route with an audience of about this many bytes.
  defp large(ctx, bytes, change \\ %{}) do
    groups = for n <- 1..div(bytes, 1_000), do: String.pad_leading("#{n}", 997, "g")
    put(ctx, Map.put(change, :allow_groups, groups))
  end

  defp sizes(%{pid: pid} = fake, sizes \\ []) do
    receive do
      {:size, ^pid, type, bytes} -> sizes(fake, [{type, bytes} | sizes])
    after
      0 -> Enum.reverse(sizes)
    end
  end

  @tag :capture_log
  test "no line of the facts is too long for the module", context do
    ctx = start(context, %{envoy_module: @warm})
    routes = for _ <- 1..45, do: large(ctx, 200_000).route_id
    huge = large(ctx, 300_000).route_id
    fake = connect(ctx.path, sizes: true)
    facts = facts(fake)
    assert %{"type" => "lookup_handle"} = next(fake)
    sizes = sizes(fake)
    assert Enum.sum(for {_, bytes} <- sizes, do: bytes) > 8 * 1024 * 1024
    for {type, bytes} <- sizes, do: assert(bytes <= 1024 * 1024 + 100, type)
    # The snapshot is full, and each other route follows alone.
    assert [%{"routes" => first}] = for(%{"type" => "route_snapshot"} = fact <- facts, do: fact)
    assert length(first) in 4..6
    later = for %{"type" => "route_upsert", "route" => route} <- facts, do: route
    sent = for route <- first ++ later, do: route["route_id"]
    assert Enum.sort(sent) == Enum.sort([ctx.route.route_id | routes])

    # The cold path has the route that is too large.
    wait(fn -> EnvoyControl.lease_valid?(ctx.opts[:envoy_control]) end)
    {:ok, route} = RouteSync.lookup_route(huge, ctx.opts)
    reader = %{ctx.principal | groups: Enum.take(route.allow_groups, 1)}
    assert {:ok, _} = mint(%{ctx | principal: reader}, route)
    assert %{"type" => "lookup_handle"} = next(fake)

    # A route can cross the limit both ways. Its streams end each time.
    large(ctx, 1_000, %{route_id: huge, route_epoch: 2})
    assert %{"type" => "route_delete", "route_id" => ^huge} = next(fake)
    assert %{"type" => "cut", "route_id" => ^huge} = next(fake)
    assert %{"type" => "route_upsert", "route" => %{"route_id" => ^huge}} = next(fake)
    large(ctx, 300_000, %{route_id: huge, route_epoch: 3})
    assert %{"type" => "route_delete", "route_id" => ^huge} = next(fake)
    assert %{"type" => "cut", "route_id" => ^huge} = next(fake)
    refute_receive {:control, _, %{"type" => "route_upsert"}}, 50

    # A caller is a fact too.
    caller = %{ctx.principal | groups: [String.duplicate("g", 300_000)]}
    :ok = EnvoyControl.put_caller(<<1::256>>, caller, 1_000, ctx.opts)
    refute_receive {:control, _, %{"type" => "caller_cache_put"}}, 50
    assert EnvoyControl.lease_valid?(ctx.opts[:envoy_control])
  end

  # Its edges have more than 8 MiB.
  defp huge_policy(version) do
    rules = for n <- 1..9, do: %{from_zone: "client", to_zone: String.duplicate("#{n}", 1_000_000), capabilities: [:route]}
    policy = TestSupport.policy()
    put_in(%{policy | version: version}.tenants["t"].rules, policy.tenants["t"].rules ++ rules)
  end

  @tag :capture_log
  test "a policy that is too long leaves a lease for the cold path", context do
    %{fake: fake} = ctx = warm(context)
    server = ctx.opts[:envoy_control]
    reload = fn policy -> {:ok, _} = Policy.reload(policy, server: ctx.opts[:policy]) end
    cold = fn fake ->
      lease = leased(fake)
      wait(fn -> EnvoyControl.lease_valid?(server) end)
      assert {:ok, grant} = mint(ctx)
      verify!(grant, lease)
      assert %{"type" => "lookup_handle"} = next(fake)
    end

    reload.(huge_policy(2))
    # The module must not keep the policy from before.
    assert %{"type" => "cut", "scope" => "all", "reason" => "policy_reload"} = next(fake)
    assert %{"type" => "expire"} = next(fake)
    cold.(fake)

    # The cuts are those of a mesh without the warm path.
    route = put(ctx, %{route_id: ctx.route.route_id, route_epoch: 2, activation_id: "second"})
    id = route.route_id
    assert %{"type" => "cut", "scope" => "route", "route_id" => ^id} = next(fake)
    {:ok, _} = RouteSync.revoke_principal("t", "uid-z", ctx.opts)
    assert %{"type" => "cut", "scope" => "principal", "started_ms" => started} = next(fake)
    assert_in_delta started, System.system_time(:millisecond), 1_000
    :ok = EnvoyControl.put_caller(<<1::256>>, ctx.principal, 1_000, ctx.opts)
    refute_receive {:control, _, _}, 50

    # The next connection gets no longer line either.
    ctx = %{ctx | route: route}
    fake = connect(ctx.path)
    lease = leased(fake)
    wait(fn -> EnvoyControl.lease_valid?(server) end)
    assert {:ok, grant} = mint(ctx)
    verify!(grant, lease)
    assert %{"type" => "lookup_handle"} = next(fake)

    reload.(%{TestSupport.policy() | version: 3})
    assert %{"type" => "cut", "scope" => "all"} = next(fake)
    assert %{"type" => "expire"} = next(fake)
    assert types(facts(fake)) == ~w(grant_key fast_path_config jwks policy tombstone route_snapshot)
  end

  test "a new policy goes to the module and cuts nothing here", context do
    %{fake: fake} = ctx = warm(context)
    assert {:ok, _} = mint(ctx)
    assert %{"type" => "lookup_handle"} = next(fake)
    {:ok, _} = Policy.reload(%{TestSupport.policy() | version: 2}, server: ctx.opts[:policy])
    edge = ["client", "reviewer", ["discover", "route"]]
    assert %{"type" => "policy", "version" => 2, "tenants" => %{"t" => %{"edges" => [^edge]}}} = next(fake)
    # The next grant waits until the module has it.
    assert {:ok, _} = mint(ctx)
    assert %{"type" => "lookup_handle"} = next(fake)
    {:ok, _} = Policy.reload(%{version: 3, tenants: %{}}, server: ctx.opts[:policy])
    assert %{"type" => "policy", "version" => 3, "tenants" => tenants} = next(fake)
    assert tenants == %{}
    refute_receive {:control, _, _}, 50
  end

  test "new keys and callers follow with the lease", context do
    # The lease and the cache must end before the revocation bound.
    ctx = warm(context, %{lease_ttl_ms: 600, caller_cache_ttl_ms: 5_000})
    server = ctx.opts[:envoy_control]
    config = Enum.find(ctx.facts, &(&1["type"] == "fast_path_config"))
    assert %{"caller_cache_ttl_ms" => 5_000, "caller_cache_key_b64" => <<_::binary-size(44)>>} = config

    :ok = EnvoyControl.put_caller(<<1::256>>, ctx.principal, 1_000, ctx.opts)
    caller = until(ctx.fake, "caller_cache_put")
    assert caller["token_hmac_b64"] == Base.encode64(<<1::256>>)
    assert %{"actor_id" => "a", "actor_uid" => "uid-a", "zone" => "client", "groups" => []} = caller["principal"]
    assert caller["cache_expires_at_ms"] - System.system_time(:millisecond) in 1..1_000

    {:ok, _} = Mesh.Keys.rotate(:mesh_jwt, ctx.opts[:keys_server])
    assert until(ctx.fake, "fast_path_config") == config
    assert %{"type" => "jwks", "keys" => [_, _]} = next(ctx.fake)
    # The same settings go once.
    for _ <- 1..3, do: assert(%{"type" => "lease"} = next(ctx.fake))

    # Without a lease, the module has no place for a caller.
    :ok = EnvoyControl.expire_lease(server)
    until(ctx.fake, "expire")
    :ok = EnvoyControl.put_caller(<<2::256>>, ctx.principal, 1_000, ctx.opts)
    refute_receive {:control, _, _}, 50
  end

  defp until(fake, type) do
    case next(fake) do
      %{"type" => ^type} = message -> message
      _ -> until(fake, type)
    end
  end

  test "an endpoint that is due gets its check, and the module the new time", context do
    ctx = warm(context, %{endpoint_ttl_ms: 1_000, endpoint_stale_while_revalidate_ms: 20_000})
    verified = System.system_time(:millisecond) - 5_000
    id = put(ctx, %{endpoint_name: "web", endpoint_verified_at_ms: verified}).route_id
    expiry = verified + 1_000
    assert %{"route" => %{"route_id" => ^id, "endpoint_expires_at_ms" => ^expiry}} = next(ctx.fake)

    Mesh.Adapter.Stub.put_endpoint(ctx.opts[:stub], "t", "uid-app", %{
      runtime_binding: %{actor_uid: "uid-app", activation_id: "first", runtime_ref: "space/app"},
      upstream_uri: "http://127.0.0.1:8099",
      parked: false
    })

    # Neither a static route nor an unknown one has a check.
    for other <- [ctx.route.route_id, "none"],
        do: raw(ctx.fake, Jason.encode!(%{type: "refresh_endpoint", route_id: other}) <> "\n")

    refute_receive {:control, _, _}, 50
    raw(ctx.fake, Jason.encode!(%{type: "refresh_endpoint", route_id: id}) <> "\n")
    # The grant is the same, so no stream ends.
    assert %{"type" => "route_upsert", "route" => %{"route_id" => ^id, "endpoint_expires_at_ms" => next}} = next(ctx.fake)
    assert next > expiry + 3_000
    refute_receive {:control, _, _}, 50
  end

  test "the module gets the new time of an endpoint that a peer checked", context do
    ctx = warm(context, %{endpoint_ttl_ms: 1_000, endpoint_stale_while_revalidate_ms: 20_000})
    verified = System.system_time(:millisecond) - 5_000
    route = put(ctx, %{endpoint_name: "web", endpoint_verified_at_ms: verified})
    id = route.route_id
    expiry = verified + 1_000
    assert %{"route" => %{"route_id" => ^id, "endpoint_expires_at_ms" => ^expiry}} = next(ctx.fake)

    hint = fn epoch, age ->
      send(
        ctx.opts[:route_sync],
        {:endpoint_verified, id, epoch, route.activation_id, route.runtime_ref, route.upstream_url, age}
      )
    end

    hint.(route.route_epoch + 1, 100)
    refute_receive {:control, _, _}, 50
    hint.(route.route_epoch, 100)
    # The grant is the same, so no stream ends.
    assert %{"type" => "route_upsert", "route" => %{"route_id" => ^id, "endpoint_expires_at_ms" => next}} = next(ctx.fake)
    assert next > expiry + 3_000 and next <= System.system_time(:millisecond) + 900
    refute_receive {:control, _, _}, 50
  end
end
