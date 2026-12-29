defmodule Mesh.AppRoutesTest do
  use ExUnit.Case, async: true
  import Mesh.TestSupport, only: [principal: 2, principal: 3, rpc: 2]
  alias Mesh.{Adapter.Stub, Audit, Config, DevIngress, Router, RouteSync, StoreGate, StreamProxy}
  alias Mesh.Ingress.{AppRoutes, ExtAuthz}
  alias Mesh.Store.Route

  @domain "mesh.localhost"
  @uid "0f8fad5b-d9cb-469f-a165-70867728950e"
  @hex "0f8fad5bd9cb469fa16570867728950e"
  @enabled %{
    route_id_format: :words,
    named_routes: %{enabled: true},
    app_routes: %{enabled: true, managed_zones: %{"bridge" => ["apps"]}}
  }
  @body %{zone: "apps", name: "quiz", allow_groups: ["server-1", "mesh-zone:bridge", "admins"]}

  defmodule Adapter do
    @behaviour Mesh.Provisioner

    @impl true
    def ensure_actor(tenant, id, zone, opts) do
      send(opts[:owner], {:ensure, {tenant, id, zone}})

      case id do
        "apps/quiz" -> {:ok, bound(opts[:uid])}
        "apps/busy" -> {:error, :overloaded}
        "apps/broken" -> {:error, :not_found}
        "apps/" <> name -> {:ok, bound("uid-" <> name)}
      end
    end

    defp bound(uid), do: %{actor_uid: uid, activation_id: "run-1", runtime_ref: "apps/app"}

    @impl true
    def suspend(_, _, _, _), do: {:ok, %{}}
  end

  setup tags do
    ingress = Map.merge(%{enabled: true, local_dev_only: true}, tags[:ingress] || @enabled)
    {:ok, config} = Config.validate(%{wedges: %{ingress: ingress}})

    opts =
      Mesh.Supervisor.names(Module.concat(__MODULE__, tags.test)) ++
        [
          config: config,
          initial_policy: policy(),
          provisioner_adapter: {Adapter, [owner: self(), uid: @uid]},
          port: 0,
          proxy_port: 0,
          sink_fun: fn _ -> :ok end
        ]

    sup = start_supervised!({Mesh.Supervisor, opts})
    client = Module.concat([__MODULE__, tags.test, "Client"])
    start_supervised!({Finch, name: client})

    upstream =
      start_supervised!(
        {Bandit, plug: DevIngress.Sandbox, ip: {127, 0, 0, 1}, port: 0, startup_log: false}
      )

    callers = %{
      "bridge" => caller("svc:chat:bridge", "bridge", ["mesh-zone:bridge"]),
      "member" => caller("member", "member", ["server-1", "book-club"]),
      "outsider" => caller("outsider", "member", ["server-2"]),
      "operator" => caller("operator", "human_operator", ["admins"]),
      "worker" => caller("worker", "coder", ["server-1"]),
      "admin" => principal("admin", "admin"),
      "foreign" => %{principal("bridge", "bridge", "other") | groups: ["mesh-zone:bridge"]},
      "dotted" => principal("a.b", "bridge")
    }

    for {token, caller} <- callers, do: Stub.put_token(opts[:stub], token, caller)
    ctx = %{opts: opts, client: client, upstream: url(upstream), callers: callers}
    for uid <- [@uid, "uid-notes", "uid-worker"], do: serve(ctx, uid)

    {_, control, _, _} =
      Enum.find(Supervisor.which_children(sup), &match?({{Bandit, _}, _, _, _}, &1))

    Map.put(ctx, :url, url(control))
  end

  defp caller(id, zone, groups), do: %{principal(id, zone) | groups: groups}

  defp policy do
    grants =
      for {from, to} <- [
            {"bridge", "apps"},
            {"member", "apps"},
            {"human_operator", "apps"},
            {"member", "coder"}
          ],
          do: %{from_zone: from, to_zone: to, capabilities: [:discover, :route]}

    %{version: 1, tenants: %{"t" => %{admin_zones: ["admin"], rules: grants}}}
  end

  defp url(listener) do
    {:ok, {_, port}} = ThousandIsland.listener_info(listener)
    "http://127.0.0.1:#{port}"
  end

  defp serve(ctx, uid, activation \\ "run-1") do
    Stub.put_endpoint(ctx.opts[:stub], "t", uid, %{
      runtime_binding: %{actor_uid: uid, activation_id: activation, runtime_ref: "apps/app"},
      upstream_uri: ctx.upstream,
      parked: false
    })
  end

  defp bearer(token), do: {"x-mesh-authorization", "Bearer " <> token}

  defp http(ctx, method, path, headers, body \\ nil) do
    response = Finch.build(method, ctx.url <> path, headers, body) |> Finch.request!(ctx.client)
    {response.status, response.body}
  end

  defp api(ctx, method, path, token, body \\ nil) do
    headers = if token, do: [bearer(token)], else: []
    body = if is_map(body), do: Jason.encode!(body), else: body
    {status, body} = http(ctx, method, path, headers, body)
    {status, Jason.decode!(body)}
  end

  defp post(ctx, fields \\ %{}, token \\ "bridge") do
    body = @body |> Map.merge(fields) |> Map.reject(&match?({_, :omit}, &1))
    api(ctx, :post, "/routes/apps", token, body)
  end

  defp remove(ctx, id, token \\ "bridge"), do: api(ctx, :delete, "/routes/apps/" <> id, token)

  defp open(ctx, host, token), do: http(ctx, :get, "/", [{"host", host}, bearer(token)])

  defp groups(body), do: Jason.decode!(body)["headers"]["x-mesh-groups"]

  defp audits(ctx) do
    for %{action: :admin} = event <- Audit.recent_events(ctx.opts[:audit_server]),
        do: Map.drop(event, [:action, :recorded_at])
  end

  describe "POST /routes/apps" do
    test "starts the app and returns a route that only its audience can open", ctx do
      assert {200, app} = post(ctx)
      assert_received {:ensure, {"t", "apps/quiz", "apps"}}
      assert %{"route_id" => id, "hostname" => host, "owner_zone" => "apps"} = app
      assert app["actor_uid"] == @uid
      assert map_size(app) == 4
      assert id =~ ~r/\Aa-[a-z]+-[a-z]+\z/
      assert host == "#{id}.#{@domain}"

      assert {:ok, route} = RouteSync.lookup_route(id, ctx.opts)
      assert %{owner_actor_id: "apps/quiz", owner_actor_uid: @uid, owner_zone: "apps"} = route
      assert %{endpoint_name: "http", allow_zones: ["bridge"], allow_principals: nil} = route
      assert route.allow_groups == @body.allow_groups

      # The app sees only the groups that the route names.
      for {token, group} <- [
            {"member", "server-1"},
            {"bridge", "mesh-zone:bridge"},
            {"operator", "admins"}
          ] do
        assert {200, body} = open(ctx, host, token)
        assert groups(body) == group
      end

      # The policy permits the zone of the outsider, and the audience does not.
      assert {403, _} = open(ctx, host, "outsider")
      # The policy hides the app from this zone, although a group matches.
      assert {404, _} = open(ctx, host, "worker")
      assert {404, _} = open(ctx, host, "foreign")
      assert {401, _} = http(ctx, :get, "/", [{"host", host}])

      identity = %{tenant_id: "t", actor_id: "svc:chat:bridge", zone: "apps", name: "quiz"}

      assert audits(ctx) == [
               Map.put(identity, :operation, "app_start"),
               Map.merge(identity, %{operation: "app_bind", route_id: id, target_id: @uid})
             ]
    end

    test "gives the same decision in ext_authz", ctx do
      {200, %{"hostname" => host}} = post(ctx)

      check = fn token ->
        ExtAuthz.check(
          %{method: "GET", path: "/", host: host, scheme: "https", headers: [bearer(token)]},
          ctx.opts
        )
      end

      for token <- ["member", "bridge", "operator"], do: assert({:allow, _} = check.(token))
      assert {:deny, %{status: 403}} = check.("outsider")
      assert {:deny, %{status: 404}} = check.("worker")
    end

    test "is idempotent, also for concurrent calls", ctx do
      results = Enum.map(1..4, fn _ -> Task.async(fn -> post(ctx) end) end) |> Task.await_many()
      assert [{200, %{"route_id" => id}}] = Enum.uniq(results)
      {:ok, route} = RouteSync.lookup_route(id, ctx.opts)

      # The order of the groups does not matter, and nothing cuts the streams.
      groups = Enum.reverse(@body.allow_groups)
      assert {200, %{"route_id" => ^id}} = post(ctx, %{allow_groups: groups, route_id: id})
      assert {:ok, ^route} = RouteSync.lookup_route(id, ctx.opts)
      assert [_] = RouteSync.list_routes(ctx.opts)

      # Another app and another endpoint get routes of their own.
      assert {200, %{"route_id" => notes}} = post(ctx, %{name: "notes"})
      assert {200, %{"route_id" => web}} = post(ctx, %{endpoint: "web"})
      assert length(Enum.uniq([id, notes, web])) == 3
    end

    test "a new audience replaces the old one and cuts its streams", ctx do
      {200, %{"route_id" => id, "hostname" => host}} = post(ctx)
      {:ok, before} = RouteSync.lookup_route(id, ctx.opts)

      ref =
        Finch.build(:get, ctx.url <> "/events", [{"host", host}, bearer("member")])
        |> Finch.async_request(ctx.client)

      assert_receive {^ref, {:status, 200}}, 2_000
      assert_receive {^ref, {:data, "data: alive" <> _}}, 2_000

      assert {200, %{"route_id" => ^id}} = post(ctx, %{allow_groups: ["server-2"]})
      assert_receive {^ref, {:error, _}}, 1_000
      assert StreamProxy.active_stream_count(ctx.opts[:stream_proxy]) == 0
      assert {403, _} = open(ctx, host, "member")
      assert {200, _} = open(ctx, host, "outsider")
      # The zone of the caller always stays in the audience.
      assert {200, body} = open(ctx, host, "bridge")
      assert groups(body) in [nil, ""]

      {:ok, route} = RouteSync.lookup_route(id, ctx.opts)
      assert route.route_epoch > before.route_epoch
      assert [%{route_id: ^id}] = RouteSync.list_routes(ctx.opts)
      assert %{operation: "app_update", route_id: ^id} = List.last(audits(ctx))
    end

    test "a route ID must name a route of the same app", ctx do
      {200, %{"route_id" => id}} = post(ctx)
      {200, %{"route_id" => notes}} = post(ctx, %{name: "notes"})
      {:ok, route} = RouteSync.lookup_route(notes, ctx.opts)
      for _ <- 1..2, do: assert_received({:ensure, _})
      before = audits(ctx)

      for other <- [notes, "a-brave-otter", @hex],
          do: assert({404, _} = post(ctx, %{route_id: other, allow_groups: ["server-2"]}))

      assert {404, _} = post(ctx, %{route_id: id, endpoint: "web"})

      # A wrong ID does not wake the app.
      refute_received {:ensure, _}
      assert audits(ctx) == before
      assert {:ok, ^route} = RouteSync.lookup_route(notes, ctx.opts)

      assert {200, %{"route_id" => ^id}} =
               post(ctx, %{route_id: id, allow_groups: ["server-2"]})
    end

    test "an app that restarted before the first request still opens", ctx do
      {200, %{"hostname" => host}} = post(ctx)
      serve(ctx, @uid, "run-2")
      assert {200, _} = open(ctx, host, "member")
    end

    test "a removed route never comes back, and the app gets another one", ctx do
      {200, %{"route_id" => id}} = post(ctx)
      assert {200, %{"removed" => true}} = remove(ctx, id)
      assert {404, _} = post(ctx, %{route_id: id})
      assert {200, %{"route_id" => next}} = post(ctx)
      refute next == id
    end
  end

  describe "a refused POST /routes/apps" do
    test "needs a caller that the runtime verifies", ctx do
      assert {401, %{"error" => "unauthorized"}} = post(ctx, %{}, nil)
      assert {401, _} = post(ctx, %{}, "unknown")
      refute_received {:ensure, _}
    end

    test "starts apps only in the managed zones of the caller", ctx do
      for zone <- ["coder", "bridge", "human_operator", "member", "unknown"],
          do: assert({403, %{"error" => "forbidden"}} = post(ctx, %{zone: zone}))

      # A tenant admin and each other zone manage nothing here.
      for token <- ["member", "worker", "operator", "admin"],
          do: assert({403, _} = post(ctx, %{}, token))

      refute_received {:ensure, _}
      assert RouteSync.list_routes(ctx.opts) == []
      assert audits(ctx) == []
    end

    test "needs an audience that names someone", ctx do
      for groups <- [
            :omit,
            nil,
            [],
            "server-1",
            %{},
            [""],
            [" "],
            ["server-1", ""],
            ["server-1", nil],
            [1],
            [["server-1"]],
            [" server-1"],
            # The app gets the groups in one header with commas between them.
            ["server-2,admins"],
            ["server-1\n"],
            ["a\u0000b"],
            [String.duplicate("a", 257)],
            Enum.map(1..65, &"server-#{&1}")
          ] do
        assert {400, %{"error" => "invalid_request"}} = post(ctx, %{allow_groups: groups})
      end

      refute_received {:ensure, _}
    end

    test "has a strict body", ctx do
      for fields <- [
            %{zone: :omit},
            %{zone: nil},
            %{zone: "apps/x"},
            %{name: :omit},
            %{name: ""},
            %{name: "../quiz"},
            %{name: "Quiz"},
            %{name: "a/b"},
            %{endpoint: nil},
            %{endpoint: ""},
            %{endpoint: "http://192.0.2.1"},
            %{route_id: 7},
            %{route_id: "A"},
            # These fields would widen the audience or move the route.
            %{allow_zones: ["member"]},
            %{allow_principals: ["outsider"]},
            %{owner_zone: "coder"},
            %{tenant: "other"},
            %{upstream_url: "http://192.0.2.1"}
          ] do
        assert {400, %{"error" => "invalid_request"}} = post(ctx, fields)
      end

      for body <- ["", "[]", "null", "{", "\"apps\""],
          do: assert({400, _} = api(ctx, :post, "/routes/apps", "bridge", body))

      large = %{name: String.duplicate("a", 70_000)}
      assert {413, %{"error" => "request_too_large"}} = post(ctx, large)
      refute_received {:ensure, _}
    end

    test "changes nothing without an audit record", ctx do
      assert {403, %{"error" => "unauditable_identity"}} = post(ctx, %{}, "dotted")
      {200, %{"route_id" => id}} = post(ctx)
      assert_received {:ensure, _}
      {:ok, route} = RouteSync.lookup_route(id, ctx.opts)

      :ok = Audit.set_sink_status(:down, ctx.opts[:audit_server])
      assert {503, %{"error" => "audit_unavailable"}} = post(ctx, %{allow_groups: ["server-2"]})
      assert {503, %{"error" => "audit_unavailable"}} = remove(ctx, id)
      refute_received {:ensure, _}
      assert {:ok, ^route} = RouteSync.lookup_route(id, ctx.opts)
    end

    test "reports a provisioner that cannot start the app", ctx do
      assert {429, %{"error" => "overloaded"}} = post(ctx, %{name: "busy"})
      assert {503, %{"error" => "unavailable"}} = post(ctx, %{name: "broken"})
      assert RouteSync.list_routes(ctx.opts) == []
    end
  end

  describe "DELETE /routes/apps/:route_id" do
    test "retires the route of a managed app", ctx do
      {200, %{"route_id" => id, "hostname" => host}} = post(ctx)
      assert {200, _} = open(ctx, host, "member")
      assert {200, %{"removed" => true}} = remove(ctx, id)
      assert {404, _} = open(ctx, host, "member")
      assert {404, %{"error" => "not_found"}} = remove(ctx, id)

      assert List.last(audits(ctx)) == %{
               tenant_id: "t",
               actor_id: "svc:chat:bridge",
               operation: "app_remove",
               route_id: id,
               target_id: @uid,
               zone: "apps"
             }
    end

    test "hides each other route", ctx do
      {200, %{"route_id" => id, "hostname" => host}} = post(ctx)
      assert {401, _} = remove(ctx, id, nil)
      absent = remove(ctx, "a-brave-otter")
      assert absent == {404, %{"error" => "not_found"}}

      # Another tenant, and callers that manage nothing.
      for token <- ["foreign", "member", "worker", "operator", "admin"],
          do: assert(remove(ctx, id, token) == absent)

      # The route of an actor in another zone.
      headers = [bearer("worker")]
      attach = Jason.encode!(rpc("attach", %{}))
      expose = Jason.encode!(rpc("expose", %{endpoint: "web"}))
      {200, _} = http(ctx, :post, "/mcp", headers, attach)
      {200, body} = http(ctx, :post, "/mcp", headers, expose)
      other = Jason.decode!(body)["result"]["structuredContent"]["route_id"]
      assert remove(ctx, other) == absent
      assert {:ok, _} = RouteSync.lookup_route(other, ctx.opts)

      # An alias belongs to the tenant admin.
      named = %{tenant: "t", owner_actor_uid: "uid-worker", endpoint: "http"}
      assert {200, _} = api(ctx, :put, "/routes/named/quiz", "admin", named)
      assert remove(ctx, "quiz") == absent
      assert {:ok, _} = RouteSync.lookup_route("quiz", ctx.opts)

      assert {200, _} = open(ctx, host, "member")
    end
  end

  test "a managed app gets no alias", ctx do
    {200, %{"hostname" => host}} = post(ctx)
    Stub.put_route(ctx.opts[:stub], "t", @hex, %{tenant_id: "t", actor_uid: @uid, zone: "apps"})
    before = audits(ctx)

    # An audience in the request does not help, because the API could not change it.
    for fields <- [%{}, %{allow_groups: ["admins"]}, %{rebind: true}, %{owner_zone: "apps"}] do
      named = Map.merge(%{tenant: "t", owner_actor_uid: @uid, endpoint: "http"}, fields)

      assert {403, %{"error" => "managed_zone"}} =
               api(ctx, :put, "/routes/named/quiz", "admin", named)
    end

    assert audits(ctx) == before
    refute RouteSync.route_id_taken?("quiz", ctx.opts)
    assert {403, _} = open(ctx, host, "outsider")

    # Generic RouteSync.put_route also refuses a managed-zone alias, and
    # AppRoutes.hidden?/2 hides any restored/replicated managed alias even with
    # an explicit audience.
    managed_alias = %{
      route_id: "quiz",
      route_kind: :named,
      shard: nil,
      rebind_generation: 0,
      tenant_id: "t",
      owner_actor_uid: @uid,
      owner_zone: "apps",
      endpoint_name: "http",
      allow_groups: ["admins"]
    }

    assert {:error, :forbidden} = RouteSync.put_route(managed_alias, ctx.opts)
    assert AppRoutes.hidden?(managed_alias, ["apps"])
    refute AppRoutes.hidden?(%{managed_alias | owner_zone: "coder"}, ["apps"])
  end

  describe "two replicas with one store" do
    @describetag :tmp_dir

    # They have no other connection, so each one knows only its own writes and
    # what the store tells it.
    setup ctx do
      store = start_supervised!({Route, name: nil, backend: :disk, data_dir: ctx.tmp_dir})
      config = ctx.opts[:config]
      config = put_in(config.adapters.route_store.backend, :postgres)

      replicas =
        for id <- [:one, :two] do
          gate = [store: store, observer: self(), hold: fn _ -> ctx[:race] == true end]
          gate = start_supervised!({StoreGate, gate}, id: {:gate, id})
          replica(ctx, config, id, gate)
        end

      %{store: store, config: config, replicas: replicas}
    end

    defp replica(ctx, config, id, store) do
      name = Module.concat([__MODULE__, ctx.test, id])
      own = [route_sync: name, route_table: Module.concat(name, "Table")]

      sync =
        own ++
          [
            name: name,
            config: config,
            pg: Module.concat(name, "NoPG"),
            node_incarnation: to_string(id),
            sandbox_domain: @domain,
            route_store: store,
            lease_ttl_ms: 200
          ]

      start_supervised!({RouteSync, sync}, id: id)
      Keyword.merge(ctx.opts, own)
    end

    defp request(fields) do
      body = Map.merge(@body, fields) |> Jason.encode!() |> Jason.decode!()
      {:ok, request} = AppRoutes.parse(body)
      request
    end

    defp ensure(ctx, opts, fields),
      do: AppRoutes.ensure(ctx.callers["bridge"], request(fields), opts)

    defp saved(ctx) do
      {:ok, %{routes: routes}} = Route.load_all(server: ctx.store)
      routes
    end

    # Both calls start the app and propose an ID before one of them writes.
    defp race(ctx) do
      tasks =
        for {opts, group} <- Enum.zip(ctx.replicas, ["server-1", "server-2"]),
            do: Task.async(fn -> ensure(ctx, opts, %{allow_groups: [group]}) end)

      {tasks, StoreGate.held(2)}
    end

    @tag race: true
    test "concurrent calls converge on one route", ctx do
      {tasks, gates} = race(ctx)
      StoreGate.release(gates)
      assert [{:ok, %{route_id: id}}, {:ok, %{route_id: id}}] = Task.await_many(tasks)
      assert [%{route_id: ^id}] = saved(ctx)

      # The records name the ID in use, not only the one that found no use.
      events = audits(ctx)
      assert [_, _] = proposed = for(%{operation: "app_bind", route_id: id} <- events, do: id)
      assert id in proposed
      assert [%{route_id: ^id}] = Enum.filter(events, &(&1.operation == "app_reuse"))
      assert [%{route_id: ^id}] = Enum.filter(events, &(&1.operation == "app_update"))

      # No older audience stays live, whichever replica changes it.
      for {opts, group} <- Enum.zip(ctx.replicas, ["server-3", "server-4"]) do
        assert {:ok, %{route_id: ^id}} = ensure(ctx, opts, %{allow_groups: [group]})
        assert [%{route_id: ^id, allow_groups: [^group]}] = saved(ctx)
        assert [%{route_id: ^id, allow_groups: [^group]}] = RouteSync.list_routes(opts)
      end
    end

    @tag race: true
    test "a call that cannot record the route in use fails", ctx do
      {tasks, gates} = race(ctx)
      :ok = Audit.set_sink_status(:down, ctx.opts[:audit_server])
      StoreGate.release(gates)

      assert [{:error, :audit_unavailable}, {:ok, %{route_id: id}}] =
               tasks |> Task.await_many() |> Enum.sort()

      assert [%{route_id: ^id, route_epoch: 1}] = saved(ctx)
    end

    test "an expected route comes back from the store before the check", ctx do
      [one, _] = ctx.replicas
      {:ok, %{route_id: id}} = ensure(ctx, one, %{})
      [route] = saved(ctx)

      # Its writer was another node, which is gone.
      gone = %{route | owner_node: "gone@remote", owner_incarnation: "gone", route_epoch: 2}
      :ok = Route.put_route(gone, server: ctx.store)
      late = replica(ctx, ctx.config, :late, ctx.store)
      assert RouteSync.list_routes(late) == []
      Process.sleep(250)

      assert_received {:ensure, _}
      assert {:error, :not_found} = ensure(ctx, late, %{route_id: id, name: "notes"})
      refute_received {:ensure, _}
      assert {:ok, %{route_id: ^id}} = ensure(ctx, late, %{route_id: id})
      assert_received {:ensure, _}
    end
  end

  test "the hex host of a managed app does not go around its audience", ctx do
    {200, _} = post(ctx)
    # A live runtime answers for the hex host of each actor.
    opts = [runtime_fallback: true] ++ ctx.opts
    route = %{tenant_id: "t", actor_uid: @uid, zone: "apps", endpoint: "http", route_epoch: 1}

    status = fn id, token ->
      host = "a-#{id}.#{@domain}"
      request = %{method: "GET", path: "/", host: host, scheme: "https", headers: [bearer(token)]}

      case ExtAuthz.check(request, opts) do
        {:allow, _} -> 200
        {:deny, %{status: status}} -> status
      end
    end

    Stub.put_route(ctx.opts[:stub], "t", @hex, route)

    for token <- ["member", "outsider", "operator", "bridge"],
        do: assert(status.(@hex, token) == 404)

    # A zone that nobody manages still works.
    worker = String.duplicate("ab", 16)
    other = %{route | actor_uid: "uid-worker", zone: "coder"}
    Stub.put_route(ctx.opts[:stub], "t", worker, other)
    assert status.(worker, "outsider") == 200

    # So does a runtime that knows an audience.
    Stub.put_route(ctx.opts[:stub], "t", @hex, Map.put(route, :allow_groups, ["server-1"]))
    assert status.(@hex, "member") == 200
    assert status.(@hex, "outsider") == 403
  end

  test "the public listener does not serve the API", ctx do
    {200, %{"route_id" => id, "hostname" => host}} = post(ctx)
    assert_received {:ensure, _}
    body = Jason.encode!(@body)

    for {method, path} <- [{"POST", "/routes/apps"}, {"DELETE", "/routes/apps/" <> id}] do
      # Envoy asks ext_authz first. Only the host of an app gets an answer.
      for public <- ["auth.localhost", @domain, "127.0.0.1"] do
        request = %{method: method, path: path, host: public, headers: [bearer("bridge")]}
        assert {:deny, %{status: 404}} = ExtAuthz.check(request, ctx.opts)
      end

      # The proxy listener never dispatches to the API.
      conn = Plug.Test.conn(method, "http://auth.localhost" <> path, body)
      conn = Plug.Conn.put_req_header(conn, "x-mesh-authorization", "Bearer bridge")
      assert Router.call(conn, [proxy_only: true] ++ ctx.opts).status in [401, 403, 404]

      # On the host of an app, the path belongs to the app.
      method = method |> String.downcase() |> String.to_existing_atom()
      assert {200, echo} = http(ctx, method, path, [{"host", host}, bearer("bridge")], body)
      assert %{"headers" => _, "method" => _} = Jason.decode!(echo)
    end

    refute_received {:ensure, _}
    assert {:ok, _} = RouteSync.lookup_route(id, ctx.opts)
  end

  describe "without the switch" do
    @tag ingress: %{route_id_format: :words, named_routes: %{enabled: true}}
    test "the API does not exist", ctx do
      assert {404, %{"error" => "not_found"}} = post(ctx)
      assert {404, %{"error" => "not_found"}} = remove(ctx, "a-brave-otter")
      refute_received {:ensure, _}
    end

    @tag ingress: Map.put(@enabled, :enabled, false)
    test "the API needs the ingress", ctx do
      assert {404, %{"error" => "not_found"}} = post(ctx)
      refute_received {:ensure, _}
    end
  end
end
