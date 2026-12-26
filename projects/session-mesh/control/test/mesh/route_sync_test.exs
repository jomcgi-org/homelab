defmodule Mesh.RouteSyncTest do
  use ExUnit.Case, async: true
  alias Mesh.{Adapter.Stub, RouteSync}
  alias Mesh.Ingress.Hostname

  @domain "apps.example.net"
  @opts [
    route_sync: __MODULE__.Sync,
    route_table: __MODULE__.Routes,
    pg: __MODULE__.PG,
    node_incarnation: "one",
    sandbox_domain: @domain,
    lease_ttl_ms: 75,
    max_partition_ms: 150
  ]

  setup context do
    if context[:cluster] do
      start_supervised!(%{id: :pg, start: {:pg, :start_link, [@opts[:pg]]}})
    end

    start_supervised!({RouteSync, Keyword.put(@opts, :name, @opts[:route_sync])})
    %{route: route()}
  end

  defp route do
    %{
      route_id: Hostname.mint_route_id(),
      shard: "a1",
      tenant_id: "t",
      route_epoch: 1,
      owner_actor_id: "app",
      owner_actor_uid: "uid-app",
      owner_zone: "sandbox",
      activation_id: "first",
      upstream_url: "http://127.0.0.1:8000"
    }
  end

  test "MESH-4 mints one permanent DNS label and validates the whole authority", %{route: route} do
    id = route.route_id
    assert id =~ ~r/\A[a-f0-9]{32}\z/
    refute id == Hostname.mint_route_id()
    assert {:ok, host} = Hostname.format_host("a1", id, @domain)
    assert host == "a1-#{id}.#{@domain}"

    assert {:ok, %{route_id: ^id, shard: "a1", host: ^host, port: nil}} =
             Hostname.parse_host(host, @domain)

    assert {:ok, %{host: ^host, port: 8443}} =
             Hostname.parse_host(String.upcase(host) <> ":8443", @domain)

    for bad <- [
          "a." <> host,
          host <> ".invalid",
          host <> ".",
          host <> ":0",
          host <> ":65536",
          host <> ":80:81",
          host <> ":443/path",
          host <> "\n",
          "s-a-#{id}.#{@domain}",
          nil
        ] do
      assert {:error, :invalid_host} = Hostname.parse_host(bad, @domain)
    end

    for shard <- ["a.b", "a-b", "A", "", String.duplicate("a", 17)],
        do: assert({:error, :invalid_host} = Hostname.format_host(shard, id, @domain))

    for domain <- ["", "test..app", "test-", ".test", String.duplicate("a", 64)],
        do: assert({:error, :invalid_host} = Hostname.format_host("a", id, domain))

    assert {:error, :invalid_host} = Hostname.format_host("a", String.duplicate("A", 32), @domain)
  end

  test "higher epochs adopt a live identity, deletion retires it", %{route: route} do
    assert :ok = RouteSync.subscribe(self(), @opts)
    assert {:ok, first} = RouteSync.put_route(route, @opts)
    assert_receive {:mesh_route_update, %{owners: %{"one" => 1}}}
    assert {:error, :stale_route_epoch} = RouteSync.put_route(route, @opts)
    other = %{route | tenant_id: "other", route_epoch: 2}
    assert {:error, :route_id_reused} = RouteSync.put_route(other, @opts)

    assert {:ok, %{seq: 2, owner_incarnation: "one"}} =
             RouteSync.put_route(%{first | route_epoch: 2}, @opts)

    assert :ok = RouteSync.delete_route(route.route_id, @opts)
    assert {:error, :not_found} = RouteSync.lookup_route(route.route_id, @opts)
    assert {:error, :route_id_reused} = RouteSync.put_route(%{route | route_epoch: 3}, @opts)
  end

  test "snapshot chunks share a sequence and fence stale owners", %{route: route} do
    {:ok, _} = RouteSync.put_route(route, @opts)
    newer = %{route | route_epoch: 3}
    assert :ok = RouteSync.merge_remote_snapshot("peer", 8, [newer, route()], [], @opts)
    assert :ok = RouteSync.merge_remote_snapshot("peer", 8, [route()], [], @opts)

    assert :ok =
             RouteSync.merge_remote_snapshot("peer", 7, [%{route | route_epoch: 4}], [], @opts)

    assert {:ok, %{owner_incarnation: "peer", route_epoch: 3}} =
             RouteSync.lookup_route(route.route_id, @opts)

    assert %{owners: %{"peer" => 8}} = RouteSync.version_vector(@opts)
    assert [a, b] = RouteSync.snapshot_chunks([chunk_size: 2] ++ @opts)
    assert length(a) == 2 and length(b) == 1
    assert a ++ b == Enum.sort_by(a ++ b, & &1.route_id)
    assert {:error, :stale_route_epoch} = RouteSync.put_route(%{route | route_epoch: 2}, @opts)

    assert {:ok, %{owner_incarnation: "one"}} =
             RouteSync.put_route(%{route | route_epoch: 4}, @opts)
  end

  test "a lost owner keeps its lease, expiry leaves later handoffs intact", %{route: route} do
    second = route()
    RouteSync.merge_remote_snapshot("peer", 1, [route, second], [], @opts)
    RouteSync.subscribe(self(), @opts)
    assert :ok = RouteSync.expire_down_owner("peer", @opts)
    assert {:ok, _} = RouteSync.lookup_route(route.route_id, @opts)
    {:ok, adopted} = RouteSync.put_route(%{second | route_epoch: 2}, @opts)
    assert_receive {:mesh_route_update, _}
    refute_receive {:mesh_route_update, _}, 20
    assert_receive {:mesh_tombstone, %{reason: :lease_expired}}, 500
    assert_receive {:mesh_route_update, _}, 500
    assert {:error, :not_found} = RouteSync.lookup_route(route.route_id, @opts)
    assert [^adopted] = RouteSync.list_routes(@opts)

    assert {:error, :route_id_reused} =
             RouteSync.put_route(%{route | tenant_id: "other", route_epoch: 4}, @opts)

    assert :ok = RouteSync.merge_remote_snapshot("peer", 1, [route, second], [], @opts)
    assert {:ok, %{owner_incarnation: "peer"}} = RouteSync.lookup_route(route.route_id, @opts)
    assert {:ok, ^adopted} = RouteSync.lookup_route(second.route_id, @opts)
  end

  test "expiration removes temporary denies without making an ID reusable", %{route: route} do
    {:ok, _} = RouteSync.put_route(route, @opts)
    {:ok, _} = RouteSync.revoke_route("t", route.route_id, @opts)
    assert RouteSync.revoked?("t", route.route_id, "a", @opts)
    expiry = System.system_time(:millisecond) + 50
    {:ok, _} = RouteSync.revoke_principal("t", "a", [credential_expires_at_ms: expiry] ++ @opts)
    assert RouteSync.revoked?("t", nil, "a", @opts)
    assert_eventually(fn -> not RouteSync.revoked?("t", nil, "a", @opts) end)
    assert_eventually(fn -> not RouteSync.revoked?("t", route.route_id, "a", @opts) end)
    assert {:error, :route_id_reused} = RouteSync.put_route(%{route | route_epoch: 2}, @opts)
  end

  test "MESH-8 stale snapshots cannot suppress a deny, and deny wins a version tie", %{
    route: route
  } do
    id = route.route_id

    RouteSync.merge_remote_snapshot(
      "peer",
      10,
      [Map.put(route, :revocation_version, 8)],
      [],
      @opts
    )

    deny = %{kind: :route, route_id: id, tenant_id: "t", revocation_version: 7}
    RouteSync.merge_remote_snapshot("peer", 1, [], [deny], @opts)
    assert {:ok, _} = RouteSync.lookup_route(id, @opts)
    RouteSync.subscribe(self(), @opts)
    RouteSync.merge_remote_snapshot("peer", 1, [], [%{deny | revocation_version: 8}], @opts)
    assert_receive {:mesh_tombstone, %{kind: :route, route_id: ^id}}
    assert {:error, :revoked} = RouteSync.lookup_route(id, @opts)
    assert RouteSync.revoked?("t", id, "a", @opts)
    refute RouteSync.revoked?("other", id, "a", @opts)
    assert {:error, :route_id_reused} = RouteSync.put_route(%{route | route_epoch: 2}, @opts)
    assert {:ok, 9} = RouteSync.revoke_principal("t", "a", @opts)
  end

  test "kill switches broadcast immediately, enforce retention and track IdP lag separately", %{
    route: route
  } do
    {:ok, _} = RouteSync.put_route(route, @opts)
    {:ok, other} = RouteSync.put_route(route(), @opts)
    RouteSync.subscribe(self(), @opts)
    now = System.system_time(:millisecond)
    expiry = now + 60_000

    assert {:ok, 1} =
             RouteSync.revoke_principal("t", "a", [credential_expires_at_ms: expiry] ++ @opts)

    assert_receive {:mesh_tombstone, %{kind: :principal, actor_uid: "a", expires_at_ms: ^expiry}}
    assert RouteSync.revoked?("t", route.route_id, "a", @opts)
    refute RouteSync.revoked?("t", route.route_id, "b", @opts)
    assert {:ok, 2} = RouteSync.revoke_route("t", route.route_id, @opts)
    assert_receive {:mesh_tombstone, %{kind: :route, expires_at_ms: until}}
    assert until >= now + 225
    assert [^other] = RouteSync.list_routes(@opts)
    assert {:ok, 3} = RouteSync.kill_tenant("t", @opts)
    assert_receive {:mesh_tombstone, %{kind: :tenant, tenant_id: "t"}}
    assert RouteSync.revoked?("t", other.route_id, "b", @opts)
    assert RouteSync.list_routes(@opts) == []

    assert {:error, :revoked} =
             RouteSync.put_route(%{other | route_epoch: 2, revocation_version: 3}, @opts)

    assert {:ok, _} = RouteSync.put_route(%{other | route_epoch: 2, revocation_version: 4}, @opts)
    refute RouteSync.revoked?("t", other.route_id, "b", @opts)
    vector = RouteSync.version_vector(@opts)
    assert RouteSync.idp_lag_ms(@opts) == 0
    assert :ok = RouteSync.record_idp_lag(300, @opts)
    assert RouteSync.idp_lag_ms(@opts) == 300
    assert RouteSync.version_vector(@opts) == vector
  end

  test "runtime lookup is tenant-scoped and cannot revive a retired ID", %{route: route} do
    stub = start_supervised!({Stub, []})

    opts =
      [tenant_id: "t", shard: "a1", runtime_fallback: true, runtime: {Stub, [server: stub]}] ++
        @opts

    Stub.put_route(stub, "t", route.route_id, %{tenant_id: "other"})
    assert {:error, :not_found} = RouteSync.lookup_route(route.route_id, opts)

    Stub.put_route(stub, "t", route.route_id, %{
      tenant_id: "t",
      actor_uid: "uid-app",
      zone: "sandbox",
      endpoint: "http://127.0.0.1",
      route_epoch: 3
    })

    assert {:error, :not_found} = RouteSync.lookup_route(route.route_id, opts)

    Stub.put_endpoint(stub, "t", "uid-app", %{
      runtime_binding: %{actor_uid: "uid-app", activation_id: "verified"},
      upstream_uri: "",
      parked: true
    })

    assert {:ok, %{owner_actor_uid: "uid-app", owner_zone: "sandbox", route_epoch: 3,
                   activation_id: "verified", parked: true, upstream_url: nil}} =
             RouteSync.lookup_route(route.route_id, opts)

    RouteSync.delete_route(route.route_id, @opts)
    assert {:error, :not_found} = RouteSync.lookup_route(route.route_id, opts)
  end

  test "the authorized Service port survives a different first Pod port, refresh and wake", ctx do
    stub = start_supervised!({Stub, []})
    id = ctx.route.route_id
    ports = [metrics: 9090, web: 8443]
    service = "https://web.team.svc:#{ports[:web]}/app"
    opts =
      [
        tenant_id: "t",
        shard: "a1",
        runtime_fallback: true,
        endpoint_ttl_ms: 0,
        runtime: {Stub, [server: stub]}
      ] ++ @opts

    Stub.put_route(stub, "t", id, %Mesh.V1.LookupRouteResponse{
      tenant_id: "t", actor_uid: "uid-app", zone: "sandbox", endpoint: service, route_epoch: 3
    })

    # Older runtimes defaulted to the first container port (metrics).
    binding = %{actor_uid: "uid-app", activation_id: "first"}
    endpoint = %{
      runtime_binding: binding,
      parked: false,
      upstream_uri: "http://192.0.2.1:#{hd(Keyword.values(ports))}"
    }
    Stub.put_endpoint(stub, "t", "uid-app", endpoint)
    assert {:ok, %{upstream_url: ^service, activation_id: "first"} = live} =
             RouteSync.lookup_route(id, opts)

    Stub.put_endpoint(stub, "t", "uid-app", %{endpoint | upstream_uri: ""})
    assert {:ok, %{upstream_url: ^service, route_epoch: 3} = fresh} =
             RouteSync.ensure_endpoint(live, opts)

    Stub.put_endpoint(stub, "t", "uid-app", %{endpoint | parked: true, upstream_uri: ""})
    assert {:ok, %{parked: true, upstream_url: nil} = parked} =
             RouteSync.ensure_endpoint(fresh, opts)

    next = %{binding | activation_id: "next"}
    Stub.put_endpoint(stub, "t", "uid-app", %{endpoint | runtime_binding: next, upstream_uri: ""})
    assert {:ok, %{upstream_url: ^service, activation_id: "next", parked: false}} =
             RouteSync.refresh_wake(parked, %{runtime_binding: next}, opts)
  end

  test "a changed runtime reference is a new grant, never a silent target switch", ctx do
    stub = start_supervised!({Stub, []})
    id = ctx.route.route_id

    opts =
      [
        tenant_id: "t",
        shard: "a1",
        runtime_fallback: true,
        endpoint_ttl_ms: 0,
        runtime: {Stub, [server: stub]}
      ] ++ @opts

    Stub.put_route(stub, "t", id, %{
      tenant_id: "t",
      actor_uid: "uid-app",
      zone: "sandbox",
      endpoint: "https://router.team.svc:8443",
      # Only the resolved binding may name the target.
      runtime_ref: "space/claimed"
    })

    endpoint = fn binding ->
      binding = Map.merge(%{actor_uid: "uid-app", activation_id: "first"}, binding)
      Stub.put_endpoint(stub, "t", "uid-app", %{runtime_binding: binding, parked: false, upstream_uri: ""})
    end

    endpoint.(%{runtime_ref: "space/app"})
    assert {:ok, %{runtime_ref: "space/app"} = first} = RouteSync.lookup_route(id, opts)
    assert {:ok, same} = RouteSync.ensure_endpoint(first, opts)
    assert same.route_epoch == first.route_epoch
    assert RouteSync.same_grant?(same, first)

    endpoint.(%{runtime_ref: "space/other"})
    assert {:ok, %{runtime_ref: "space/other"} = moved} = RouteSync.ensure_endpoint(same, opts)
    assert moved.route_epoch == first.route_epoch + 1
    refute RouteSync.same_grant?(%{moved | route_epoch: first.route_epoch}, first)

    endpoint.(%{})
    assert {:ok, %{runtime_ref: nil}} = RouteSync.ensure_endpoint(moved, opts)
  end

  test "a static route has no runtime reference unless the grant names one", %{route: route} do
    assert {:ok, %{runtime_ref: nil} = saved} = RouteSync.put_route(route, @opts)
    assert {:ok, ^saved} = RouteSync.ensure_endpoint(saved, @opts)
    assert RouteSync.same_grant?(saved, Map.delete(saved, :runtime_ref))
    named = Map.merge(route, %{route_epoch: 2, runtime_ref: "space/app"})
    assert {:ok, %{runtime_ref: "space/app"}} = RouteSync.put_route(named, @opts)
  end

  test "runtime endpoint names are resolved with the verified actor binding", %{route: route} do
    stub = start_supervised!({Stub, []})
    opts =
      [tenant_id: "t", shard: "a1", runtime_fallback: true, runtime: {Stub, [server: stub]}] ++
        @opts

    Stub.put_route(stub, "t", route.route_id, %{
      tenant_id: "t", actor_uid: "uid-app", zone: "sandbox", endpoint: "web", route_epoch: 3
    })

    assert {:error, :not_found} = RouteSync.lookup_route(route.route_id, opts)

    Stub.put_endpoint(stub, "t", "uid-app", %{
      runtime_binding: %{actor_uid: "uid-app", activation_id: "second"},
      parked: false,
      upstream_uri: "https://app.example.org/web"
    })

    assert {:ok, %{endpoint_name: "web", activation_id: "second",
                   upstream_url: "https://app.example.org/web"}} =
             RouteSync.lookup_route(route.route_id, opts)
  end

  @tag :tmp_dir
  test "a join after same-epoch reverification shares a durable grant and rejects conflicts", ctx do
    store = start_supervised!({Mesh.Store.Route, name: nil, backend: :disk, data_dir: ctx.tmp_dir})
    stub = start_supervised!({Stub, []})
    opts = [runtime: {Stub, [server: stub]}, endpoint_ttl_ms: 0] ++ @opts
    route = Map.merge(ctx.route, %{endpoint_name: "web", endpoint_verified_at_ms: 1})
    Stub.put_endpoint(stub, "t", route.owner_actor_uid, %{
      runtime_binding: %{actor_uid: route.owner_actor_uid, activation_id: route.activation_id},
      parked: false,
      upstream_uri: route.upstream_url
    })

    {:ok, first} = RouteSync.put_route(route, opts)
    # Simulate a remote owner. A local owner's restart would advance the epoch.
    remote = fn grant -> %{grant | owner_node: "writer@remote"} end
    disk = [
      name: nil,
      route_store: store,
      pg: __MODULE__.NoPG,
      clustered: true,
      sandbox_domain: @domain
    ]

    replica = start_supervised!({RouteSync, [route_table: __MODULE__.First] ++ disk}, id: :first)
    :ok =
      RouteSync.merge_remote_snapshot("one", first.seq, [remote.(first)], [], route_sync: replica)

    assert {:ok, %{routes: [saved]}} = Mesh.Store.Route.load_all(server: store)
    refute Map.has_key?(saved, :endpoint_verified_at_ms)

    {:ok, fresh} = RouteSync.ensure_endpoint(first, opts)
    assert fresh.endpoint_verified_at_ms > first.endpoint_verified_at_ms
    assert fresh.route_epoch == first.route_epoch
    join = start_supervised!({RouteSync, [route_table: __MODULE__.Joining] ++ disk}, id: :joining)
    joining = [route_sync: join, route_table: __MODULE__.Joining]
    :ok = RouteSync.merge_remote_snapshot("one", fresh.seq, [remote.(fresh)], [], joining)
    assert {:ok, accepted} = RouteSync.lookup_route(route.route_id, joining)
    assert RouteSync.same_grant?(accepted, remote.(fresh))
    assert is_nil(accepted.endpoint_verified_at_ms)

    # A different writer wins the next epoch before this replica publishes.
    :ok = Mesh.Store.Route.put_route(%{saved | route_epoch: 2, seq: 2}, server: store)
    assert {:error, :stale_route_epoch} =
             RouteSync.put_route(%{accepted | route_epoch: 2}, joining)
    assert :ok =
             RouteSync.merge_remote_snapshot("loser", 2, [%{route | route_epoch: 2}], [], joining)
    assert Process.alive?(join)
    assert {:ok, ^accepted} = RouteSync.lookup_route(route.route_id, joining)

    deny = %{kind: :tenant, tenant_id: "t", revocation_version: 5, expires_at_ms: :infinity}
    :ok = Mesh.Store.Route.put_tombstone({:tenant, "t"}, deny, server: store)
    assert {:error, :stale_version} = RouteSync.kill_tenant("t", joining)
    assert Process.alive?(join)
  end

  @tag :tmp_dir
  test "shared store polling cannot renew an expired remote owner at the same epoch", ctx do
    # Exercise the Postgres polling path against a deterministic Route store.
    store = start_supervised!({Mesh.Store.Route, name: nil, backend: :disk, data_dir: ctx.tmp_dir})
    opts = [
      route_table: __MODULE__.PollTable,
      route_sync: __MODULE__.Poll,
      route_store: store,
      config: put_in(Mesh.Config.default().adapters.route_store.backend, :postgres),
      lease_ttl_ms: 75,
      clustered: true,
      pg: __MODULE__.NoPG
    ]

    sync = start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])}, id: :poll)
    route = Map.put(ctx.route, :owner_node, "peer@remote")
    :ok = RouteSync.merge_remote_snapshot("peer", 1, [route], [], opts)
    :ok = RouteSync.subscribe(self(), opts)
    :ok = RouteSync.expire_down_owner("peer", opts)
    assert_receive {:mesh_tombstone, %{reason: :lease_expired}}, 1_000
    send(sync, :sync_authority)
    RouteSync.authority_time(opts)
    assert {:error, :not_found} = RouteSync.lookup_route(route.route_id, opts)

    {:ok, %{routes: [persisted]}} = Mesh.Store.Route.load_all(server: store)
    :ok = Mesh.Store.Route.put_route(%{persisted | route_epoch: 2, seq: 2}, server: store)
    send(sync, :sync_authority)
    RouteSync.authority_time(opts)
    assert {:ok, %{route_epoch: 2}} = RouteSync.lookup_route(route.route_id, opts)
  end

  defmodule FlakyStore do
    use GenServer

    def start_link(opts), do: GenServer.start_link(__MODULE__, opts)
    def set_fail(pid, fail?), do: GenServer.call(pid, {:set_fail, fail?})
    def set_fail_deny(pid, fail?), do: GenServer.call(pid, {:set_fail_deny, fail?})
    def set_fail_route(pid, id), do: GenServer.call(pid, {:set_fail_route, id})

    @impl true
    def init(opts) do
      {:ok,
       %{
         store: Keyword.get(opts, :store),
         fail?: false,
         fail_deny?: false,
         fail_route: nil,
         routes: %{},
         tombstones: %{}
       }}
    end

    @impl true
    def handle_call({:set_fail, fail?}, _from, state),
      do: {:reply, :ok, %{state | fail?: fail?}}

    def handle_call({:set_fail_deny, fail?}, _from, state),
      do: {:reply, :ok, %{state | fail_deny?: fail?}}

    def handle_call({:set_fail_route, id}, _from, state),
      do: {:reply, :ok, %{state | fail_route: id}}

    def handle_call({:put, _}, _from, %{fail?: true} = state),
      do: {:reply, {:error, :eio}, state}

    def handle_call({:put, %{route_id: id}}, _from, %{fail_route: id} = state) when is_binary(id),
      do: {:reply, {:error, :eio}, state}

    def handle_call({:deny, _, _}, _from, %{fail_deny?: true} = state),
      do: {:reply, {:error, :eio}, state}

    def handle_call(:load, _from, %{store: nil} = state) do
      {:reply,
       {:ok, %{routes: Map.values(state.routes), retired: [], tombstones: Map.to_list(state.tombstones)}},
       state}
    end

    def handle_call({:put, route}, _from, %{store: nil} = state),
      do: {:reply, :ok, put_in(state.routes[route.route_id], route)}

    def handle_call({:deny, key, deny}, _from, %{store: nil} = state),
      do: {:reply, :ok, put_in(state.tombstones[key], deny)}

    def handle_call(op, _from, state),
      do: {:reply, GenServer.call(state.store, op, :infinity), state}
  end

  @tag :tmp_dir
  test "transient peer store failure preserves incomplete state and retries on next pull", ctx do
    start_supervised!(%{id: :retry_pg, start: {:pg, :start_link, [__MODULE__.RetryPG]}})
    real_store = start_supervised!({Mesh.Store.Route, name: nil, backend: :disk, data_dir: ctx.tmp_dir})
    flaky = start_supervised!({FlakyStore, store: real_store})

    peer_opts = [
      route_table: __MODULE__.RetryPeerTable,
      route_sync: __MODULE__.RetryPeer,
      node_incarnation: "peer-owner",
      clustered: true,
      pg: __MODULE__.RetryPG,
      lease_ttl_ms: 5_000,
      sandbox_domain: @domain
    ]

    peer = start_supervised!({RouteSync, Keyword.put(peer_opts, :name, peer_opts[:route_sync])}, id: :retry_peer)
    {:ok, _} = RouteSync.put_route(ctx.route, peer_opts)
    :ok = FlakyStore.set_fail(flaky, true)

    opts = [
      route_table: __MODULE__.RetryTable,
      route_sync: __MODULE__.RetrySync,
      route_store: flaky,
      clustered: true,
      pg: __MODULE__.RetryPG,
      lease_ttl_ms: 5_000,
      sandbox_domain: @domain
    ]

    sync = start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])}, id: :retry)

    assert_eventually(fn ->
      state = :sys.get_state(sync)
      MapSet.member?(state.incomplete, "peer-owner") and state.pulls == %{}
    end)

    state = :sys.get_state(sync)
    assert MapSet.member?(state.incomplete, "peer-owner")
    assert Map.get(state.vector.owners, "peer-owner", 0) == 0
    assert is_nil(state.peer_contacts[peer])
    assert {:error, :not_found} = RouteSync.lookup_route(ctx.route.route_id, opts)

    :ok = FlakyStore.set_fail(flaky, false)
    send(sync, :sync_authority)

    assert_eventually(fn ->
      match?({:ok, _}, RouteSync.lookup_route(ctx.route.route_id, opts)) and
        not MapSet.member?(:sys.get_state(sync).incomplete, "peer-owner")
    end, 400)

    recovered = :sys.get_state(sync)
    assert {:ok, _} = RouteSync.lookup_route(ctx.route.route_id, opts)
    refute MapSet.member?(recovered.incomplete, "peer-owner")
    assert Map.get(recovered.vector.owners, "peer-owner") >= 1
    assert is_integer(recovered.peer_contacts[peer])
  end

  @tag :tmp_dir
  test "failed deny persistence cuts streams immediately and blocks freshness until retried", ctx do
    start_supervised!(%{id: :deny_pg, start: {:pg, :start_link, [__MODULE__.DenyPG]}})
    real_store = start_supervised!({Mesh.Store.Route, name: nil, backend: :disk, data_dir: ctx.tmp_dir})
    flaky = start_supervised!({FlakyStore, store: real_store})

    peer_opts = [
      route_table: __MODULE__.DenyPeerTable,
      route_sync: __MODULE__.DenyPeer,
      node_incarnation: "deny-owner",
      clustered: true,
      pg: __MODULE__.DenyPG,
      lease_ttl_ms: 5_000,
      sandbox_domain: @domain
    ]

    peer = start_supervised!({RouteSync, Keyword.put(peer_opts, :name, peer_opts[:route_sync])}, id: :deny_peer)
    {:ok, _} = RouteSync.revoke_principal("t", "revoked-actor", peer_opts)
    :ok = FlakyStore.set_fail_deny(flaky, true)

    opts = [
      route_table: __MODULE__.DenyTable,
      route_sync: __MODULE__.DenySync,
      route_store: flaky,
      clustered: true,
      pg: __MODULE__.DenyPG,
      lease_ttl_ms: 5_000,
      sandbox_domain: @domain
    ]

    sync = start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])}, id: :deny_sync)

    assert_eventually(fn ->
      state = :sys.get_state(sync)
      RouteSync.revoked?("t", nil, "revoked-actor", opts) and state.pulls == %{}
    end)

    state = :sys.get_state(sync)
    assert MapSet.member?(state.incomplete, "deny-owner")
    assert map_size(state.pending_denies) == 1
    assert is_nil(state.peer_contacts[peer])
    assert {:ok, %{tombstones: []}} = Mesh.Store.Route.load_all(server: real_store)

    # A second pull while the store is still failing must NOT clear freshness.
    send(sync, :sync_authority)
    assert_eventually(fn -> :sys.get_state(sync).pulls == %{} end)
    still_failing = :sys.get_state(sync)
    assert MapSet.member?(still_failing.incomplete, "deny-owner")
    assert map_size(still_failing.pending_denies) == 1
    assert is_nil(still_failing.peer_contacts[peer])

    # Once the store recovers, the pending deny persists durably and freshness restores.
    :ok = FlakyStore.set_fail_deny(flaky, false)
    send(sync, :sync_authority)

    assert_eventually(fn ->
      s = :sys.get_state(sync)
      s.pending_denies == %{} and not MapSet.member?(s.incomplete, "deny-owner")
    end, 400)

    recovered = :sys.get_state(sync)
    assert is_integer(recovered.peer_contacts[peer])
    assert {:ok, %{tombstones: [{{:principal, "t", "revoked-actor"}, _}]}} =
             Mesh.Store.Route.load_all(server: real_store)
  end

  test "partial multi-chunk snapshot failure defers owner seq until all 257 routes persist" do
    start_supervised!(%{id: :chunk_pg, start: {:pg, :start_link, [__MODULE__.ChunkPG]}})
    flaky = start_supervised!({FlakyStore, store: nil})

    peer_opts = [
      route_table: __MODULE__.ChunkPeerTable,
      route_sync: __MODULE__.ChunkPeer,
      node_incarnation: "chunk-owner",
      clustered: true,
      pg: __MODULE__.ChunkPG,
      lease_ttl_ms: 5_000,
      sandbox_domain: @domain
    ]

    peer = start_supervised!({RouteSync, Keyword.put(peer_opts, :name, peer_opts[:route_sync])}, id: :chunk_peer)

    routes =
      for _ <- 1..257 do
        {:ok, saved} = RouteSync.put_route(route(), peer_opts)
        saved
      end

    # Fail the last route in sorted order (which lands in the second 256-route chunk).
    last_id = routes |> Enum.map(& &1.route_id) |> Enum.max()
    :ok = FlakyStore.set_fail_route(flaky, last_id)

    opts = [
      route_table: __MODULE__.ChunkTable,
      route_sync: __MODULE__.ChunkSync,
      route_store: flaky,
      clustered: true,
      pg: __MODULE__.ChunkPG,
      lease_ttl_ms: 5_000,
      sandbox_domain: @domain
    ]

    sync = start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])}, id: :chunk_sync)

    assert_eventually(fn ->
      state = :sys.get_state(sync)
      length(RouteSync.list_routes(opts)) == 256 and state.pulls == %{}
    end, 400)

    partial = :sys.get_state(sync)
    assert MapSet.member?(partial.incomplete, "chunk-owner")
    assert Map.get(partial.vector.owners, "chunk-owner", 0) == 0
    assert is_nil(partial.peer_contacts[peer])
    assert {:error, :not_found} = RouteSync.lookup_route(last_id, opts)

    :ok = FlakyStore.set_fail_route(flaky, nil)
    send(sync, :sync_authority)

    assert_eventually(fn ->
      match?({:ok, _}, RouteSync.lookup_route(last_id, opts)) and
        not MapSet.member?(:sys.get_state(sync).incomplete, "chunk-owner")
    end, 400)

    complete = :sys.get_state(sync)
    assert length(RouteSync.list_routes(opts)) == 257
    assert Map.get(complete.vector.owners, "chunk-owner") == 257
    assert is_integer(complete.peer_contacts[peer])
  end

  @tag :tmp_dir
  test "store replay after last-peer retirement preserves pending extended denies and blocks freshness", ctx do
    start_supervised!(%{id: :replay_pg, start: {:pg, :start_link, [__MODULE__.ReplayPG]}})
    real_store = start_supervised!({Mesh.Store.Route, name: nil, backend: :disk, data_dir: ctx.tmp_dir})
    now = System.system_time(:millisecond)
    older_expiry = now + 60_000
    extended_expiry = now + 600_000

    :ok =
      Mesh.Store.Route.put_tombstone(
        {:principal, "t", "actor-ext"},
        %{
          kind: :principal,
          tenant_id: "t",
          actor_uid: "actor-ext",
          revocation_version: 1,
          expires_at_ms: older_expiry,
          emitted_at_ms: now,
          deleted: false
        },
        server: real_store
      )

    flaky = start_supervised!({FlakyStore, store: real_store})

    peer_opts = [
      route_table: __MODULE__.ReplayPeerTable,
      route_sync: __MODULE__.ReplayPeer,
      node_incarnation: "retiring-peer",
      clustered: true,
      pg: __MODULE__.ReplayPG,
      lease_ttl_ms: 5_000,
      sandbox_domain: @domain
    ]

    peer =
      start_supervised!({RouteSync, Keyword.put(peer_opts, :name, peer_opts[:route_sync])},
        id: :replay_peer
      )

    {:ok, _} =
      RouteSync.revoke_principal(
        "t",
        "actor-ext",
        [credential_expires_at_ms: extended_expiry] ++ peer_opts
      )

    :ok = FlakyStore.set_fail_deny(flaky, true)

    opts = [
      route_table: __MODULE__.ReplayTable,
      route_sync: __MODULE__.ReplaySync,
      route_store: flaky,
      clustered: true,
      pg: __MODULE__.ReplayPG,
      lease_ttl_ms: 5_000,
      sandbox_domain: @domain
    ]

    sync = start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])}, id: :replay_sync)

    assert_eventually(fn ->
      s = :sys.get_state(sync)
      map_size(s.pending_denies) == 1 and s.pulls == %{}
    end)

    # Retire the last peer so the replica falls back to store polling.
    assert :ok = RouteSync.retire_peer(peer, opts)
    stop_supervised!(:replay_peer)
    before_fresh = RouteSync.authority_time(opts)

    Process.sleep(15)
    send(sync, :sync_authority)
    after_failed_replay = RouteSync.authority_time(opts)
    state_after_replay = :sys.get_state(sync)

    assert map_size(state_after_replay.pending_denies) == 1
    assert after_failed_replay == before_fresh

    assert {:ok, %{tombstones: [{{:principal, "t", "actor-ext"}, %{expires_at_ms: ^older_expiry}}]}} =
             Mesh.Store.Route.load_all(server: real_store)

    # Once the store recovers, the extended deny persists and freshness advances.
    :ok = FlakyStore.set_fail_deny(flaky, false)
    Process.sleep(15)
    send(sync, :sync_authority)

    assert_eventually(fn ->
      :sys.get_state(sync).pending_denies == %{} and RouteSync.authority_time(opts) > before_fresh
    end)

    assert {:ok, %{tombstones: [{{:principal, "t", "actor-ext"}, %{expires_at_ms: ^extended_expiry}}]}} =
             Mesh.Store.Route.load_all(server: real_store)
  end

  test "same-sequence reconnection after lease expiry advances the vector" do
    start_supervised!(%{id: :same_seq_pg, start: {:pg, :start_link, [__MODULE__.SameSeqPG]}})

    peer_opts = [
      route_table: __MODULE__.SameSeqPeerTable,
      route_sync: __MODULE__.SameSeqPeer,
      node_incarnation: "same-seq-owner",
      clustered: true,
      pg: __MODULE__.SameSeqPG,
      lease_ttl_ms: 5_000,
      sandbox_domain: @domain
    ]

    peer =
      start_supervised!({RouteSync, Keyword.put(peer_opts, :name, peer_opts[:route_sync])},
        id: :same_seq_peer
      )

    {:ok, live} = RouteSync.put_route(route(), peer_opts)

    opts = [
      route_table: __MODULE__.SameSeqTable,
      route_sync: __MODULE__.SameSeqSync,
      clustered: true,
      pg: __MODULE__.SameSeqPG,
      lease_ttl_ms: 50,
      sandbox_domain: @domain
    ]

    sync = start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])}, id: :same_seq_sync)

    assert_eventually(fn ->
      match?({:ok, _}, RouteSync.lookup_route(live.route_id, opts)) and
        not MapSet.member?(:sys.get_state(sync).incomplete, "same-seq-owner")
    end)

    # Disconnect the peer and let its lease expire on the replica.
    :ok = :pg.leave(__MODULE__.SameSeqPG, {RouteSync, :owners}, peer)

    assert_eventually(fn ->
      RouteSync.lookup_route(live.route_id, opts) == {:error, :not_found} and
        MapSet.member?(:sys.get_state(sync).incomplete, "same-seq-owner")
    end, 400)

    post_expiry_version = RouteSync.version_vector(opts)

    refute Enum.any?(RouteSync.list_routes(opts), &(&1.route_id == live.route_id))

    # Reconnect the same peer without advancing its sequence.
    :ok = :pg.join(__MODULE__.SameSeqPG, {RouteSync, :owners}, peer)

    assert_eventually(fn ->
      match?({:ok, _}, RouteSync.lookup_route(live.route_id, opts)) and
        not MapSet.member?(:sys.get_state(sync).incomplete, "same-seq-owner")
    end, 400)

    recovered_version = RouteSync.version_vector(opts)

    assert recovered_version != post_expiry_version
    assert Enum.any?(RouteSync.list_routes(opts), &(&1.route_id == live.route_id))
  end

  @tag :tmp_dir
  test "same-sequence recovery preserves unpublished route changes across a failed deny retry", ctx do
    start_supervised!(%{id: :retry_seq_pg, start: {:pg, :start_link, [__MODULE__.RetrySeqPG]}})
    real_store = start_supervised!({Mesh.Store.Route, name: nil, backend: :disk, data_dir: ctx.tmp_dir})
    flaky = start_supervised!({FlakyStore, store: real_store})

    peer_opts = [
      route_table: __MODULE__.RetrySeqPeerTable,
      route_sync: __MODULE__.RetrySeqPeer,
      node_incarnation: "retry-seq-owner",
      clustered: true,
      pg: __MODULE__.RetrySeqPG,
      lease_ttl_ms: 5_000,
      sandbox_domain: @domain
    ]

    peer =
      start_supervised!({RouteSync, Keyword.put(peer_opts, :name, peer_opts[:route_sync])},
        id: :retry_seq_peer
      )

    {:ok, live} = RouteSync.put_route(route(), peer_opts)

    opts = [
      route_table: __MODULE__.RetrySeqTable,
      route_sync: __MODULE__.RetrySeqSync,
      route_store: flaky,
      clustered: true,
      pg: __MODULE__.RetrySeqPG,
      lease_ttl_ms: 50,
      sandbox_domain: @domain
    ]

    sync = start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])}, id: :retry_seq_sync)

    assert_eventually(fn ->
      match?({:ok, _}, RouteSync.lookup_route(live.route_id, opts)) and
        not MapSet.member?(:sys.get_state(sync).incomplete, "retry-seq-owner")
    end)

    # Disconnect the peer and let its lease expire on the replica.
    :ok = :pg.leave(__MODULE__.RetrySeqPG, {RouteSync, :owners}, peer)

    assert_eventually(fn ->
      RouteSync.lookup_route(live.route_id, opts) == {:error, :not_found} and
        MapSet.member?(:sys.get_state(sync).incomplete, "retry-seq-owner")
    end, 400)

    post_expiry_version = RouteSync.version_vector(opts)

    refute Enum.any?(RouteSync.list_routes(opts), &(&1.route_id == live.route_id))

    # Block deny writes and inject an unrelated pending deny while reconnecting the
    # peer at the same sequence so the route restores on a failed pull.
    :ok = FlakyStore.set_fail_deny(flaky, true)

    unrelated_deny = %{
      kind: :principal,
      tenant_id: "t",
      actor_uid: "unrelated-actor",
      revocation_version: 1,
      expires_at_ms: System.system_time(:millisecond) + 60_000,
      emitted_at_ms: System.system_time(:millisecond),
      deleted: false
    }

    :ok = RouteSync.merge_remote_snapshot("other-owner", 1, [], [unrelated_deny], opts)
    assert map_size(:sys.get_state(sync).pending_denies) == 1

    # Capture the vector version after the unrelated deny landed (still missing the route).
    before_retry_version = RouteSync.version_vector(opts)

    refute Enum.any?(RouteSync.list_routes(opts), &(&1.route_id == live.route_id))

    :ok = :pg.join(__MODULE__.RetrySeqPG, {RouteSync, :owners}, peer)

    # The route restores in ETS, but completion fails due to the pending deny.
    assert_eventually(fn ->
      s = :sys.get_state(sync)

      match?({:ok, _}, RouteSync.lookup_route(live.route_id, opts)) and
        MapSet.member?(s.changed_owners, "retry-seq-owner") and
        MapSet.member?(s.incomplete, "retry-seq-owner")
    end, 400)

    # Now recover deny writes. On the retry pull the route is already live and
    # skipped, yet completion must still advance the vector for subscribers.
    :ok = FlakyStore.set_fail_deny(flaky, false)
    send(sync, :sync_authority)

    assert_eventually(fn ->
      s = :sys.get_state(sync)
      s.pending_denies == %{} and not MapSet.member?(s.incomplete, "retry-seq-owner")
    end, 400)

    recovered_version = RouteSync.version_vector(opts)

    assert recovered_version != before_retry_version
    assert recovered_version != post_expiry_version
    assert Enum.any?(RouteSync.list_routes(opts), &(&1.route_id == live.route_id))
  end

  @tag :cluster
  test "pg joins pull existing routes, drain transfers ownership and revokes reach peers", %{
    route: route
  } do
    {:ok, _} = RouteSync.put_route(route, @opts)

    remote =
      [route_sync: __MODULE__.Other, route_table: __MODULE__.OtherRoutes, node_incarnation: "two"] ++
        @opts

    start_supervised!({RouteSync, Keyword.put(remote, :name, remote[:route_sync])}, id: :other)
    assert_eventually(fn -> match?({:ok, _}, RouteSync.lookup_route(route.route_id, remote)) end)
    assert {:ok, 1} = RouteSync.drain_routes(node(), [remote_opts: remote] ++ @opts)

    assert {:ok, %{owner_incarnation: "two", route_epoch: 2}} =
             RouteSync.lookup_route(route.route_id, @opts)

    RouteSync.subscribe(self(), @opts)
    {:ok, _} = RouteSync.revoke_route("t", route.route_id, remote)
    assert_receive {:mesh_tombstone, %{kind: :route}}, 1_000
    assert RouteSync.list_routes(@opts) == []
  end

  defp assert_eventually(fun, attempts \\ 100)
  defp assert_eventually(fun, 0), do: assert(fun.())

  defp assert_eventually(fun, n) do
    unless fun.() do
      Process.sleep(5)
      assert_eventually(fun, n - 1)
    end
  end

  @incremental {RouteSync, :incremental}

  # Plays the part of a peer of this release, which tells that it tracks gaps.
  defp ask(sync, known), do: ask_legacy(sync, Map.put(known, @incremental, true))

  # The previous release sends the bare vector.
  defp ask_legacy(sync, known) do
    skip_deltas()
    ref = make_ref()
    send(sync, {:pull, self(), known, ref})
    assert_receive {:owner, ^sync, "one", seq, denies}, 1_000
    {seq, denies, answer(ref, [])}
  end

  # A member also gets each change at once, apart from its pulls.
  defp skip_deltas do
    receive do
      {:delta, "one", _, _, _} -> skip_deltas()
    after
      0 -> :ok
    end
  end

  defp answer(ref, routes) do
    receive do
      {:delta, "one", _, more, []} -> answer(ref, routes ++ more)
      {:complete, _, "one", ^ref} -> Enum.map(routes, & &1.route_id)
    after
      1_000 -> flunk("no complete answer")
    end
  end

  @tag :cluster
  test "a pull sends only the grants and retirements that a member can lack", ctx do
    sync = Process.whereis(@opts[:route_sync])
    {:ok, first} = RouteSync.put_route(ctx.route, @opts)
    gone = route()
    {:ok, _} = RouteSync.put_route(gone, @opts)
    :ok = RouteSync.delete_route(gone.route_id, @opts)

    # The node does not know this peer yet. A delta could have missed it.
    assert {seq, [%{route_id: retired}], [id]} = ask(sync, %{"one" => 99})
    assert {retired, id} == {gone.route_id, first.route_id}
    assert {^seq, [_], [^id]} = ask(sync, %{"one" => seq})

    :ok = :pg.join(@opts[:pg], {RouteSync, :owners}, self())
    assert_eventually(fn -> is_map_key(:sys.get_state(sync).peers, self()) end)

    # The first answer to a member is a full one. The next one repeats nothing.
    assert {^seq, [_], [^id]} = ask(sync, %{"one" => seq})
    assert {^seq, [], []} = ask(sync, %{"one" => seq})

    {:ok, second} = RouteSync.put_route(route(), @opts)
    assert {next, [], [added]} = ask(sync, %{"one" => seq})
    assert added == second.route_id
    :ok = RouteSync.delete_route(added, @opts)
    assert {_, [%{route_id: ^added}], []} = ask(sync, %{"one" => next})

    # A peer that lost its state names no sequence for this owner.
    assert {_, denies, [^id]} = ask(sync, %{})
    assert length(denies) == 2

    # A principal denial is short, so each answer repeats it.
    {:ok, _} = RouteSync.revoke_principal("t", "uid", @opts)
    for _ <- 1..2, do: assert({_, [%{kind: :principal}], []} = ask(sync, %{"one" => 99}))

    :ok = :pg.leave(@opts[:pg], {RouteSync, :owners}, self())
    assert_eventually(fn -> not is_map_key(:sys.get_state(sync).peers, self()) end)
    assert {_, [_, _, _], [^id]} = ask(sync, %{"one" => next})
  end

  @tag :cluster
  test "a peer of the previous release gets every grant and retirement each time", ctx do
    sync = Process.whereis(@opts[:route_sync])
    {:ok, first} = RouteSync.put_route(ctx.route, @opts)
    {:ok, second} = RouteSync.put_route(route(), @opts)
    gone = route()
    {:ok, _} = RouteSync.put_route(gone, @opts)
    :ok = RouteSync.delete_route(gone.route_id, @opts)
    :ok = :pg.join(@opts[:pg], {RouteSync, :owners}, self())
    assert_eventually(fn -> is_map_key(:sys.get_state(sync).peers, self()) end)
    all = Enum.sort([first.route_id, second.route_id])

    # It can name the newest sequence and still lack an older grant.
    for _ <- 1..3 do
      seq = RouteSync.version_vector(@opts).owners["one"]
      assert {^seq, [%{route_id: retired}], ids} = ask_legacy(sync, %{"one" => seq})
      assert {retired, Enum.sort(ids)} == {gone.route_id, all}
    end

    # A legacy answer does not count as the full answer of a later release.
    seq = RouteSync.version_vector(@opts).owners["one"]
    assert {^seq, [_], ids} = ask(sync, %{"one" => seq})
    assert Enum.sort(ids) == all
    assert {^seq, [], []} = ask(sync, %{"one" => seq})
  end

  @tag :cluster
  test "a pull carries the capability in a form that the previous release accepts", ctx do
    sync = Process.whereis(@opts[:route_sync])
    {:ok, _} = RouteSync.put_route(ctx.route, @opts)
    :ok = :pg.join(@opts[:pg], {RouteSync, :owners}, self())
    # The previous release matches only this tuple and has no catch-all clause.
    assert_receive {:pull, ^sync, known, ref} when is_reference(ref), 1_000
    assert known[@incremental] == true
    # It reads its own owner, always a string, with a default of -1.
    assert Map.get(known, "two", -1) == -1
    assert [{"one", seq}] = Enum.filter(known, fn {owner, _} -> is_binary(owner) end)
    assert is_integer(seq)
  end

  @tag :cluster
  test "a snapshot from a handoff makes the next pull ask for all grants", ctx do
    sync = Process.whereis(@opts[:route_sync])
    remote = Map.merge(ctx.route, %{seq: 12, owner_node: node()})
    :ok = RouteSync.merge_remote_snapshot("two", 12, [remote], [], @opts)
    :ok = :pg.join(@opts[:pg], {RouteSync, :owners}, self())


    # The delta with sequence 11 arrives after the snapshot, so it has no effect.
    late = Map.merge(route(), %{seq: 11, owner_node: node()})
    send(sync, {:delta, "two", 11, [late], []})
    assert_eventually(fn -> is_map_key(:sys.get_state(sync).peers, self()) end)
    assert {:error, :not_found} = RouteSync.lookup_route(late.route_id, @opts)

    assert [known | _] = pulls_until_named(sync, "two", 12, [late, remote])
    refute is_map_key(known, "two")
    assert {:ok, _} = RouteSync.lookup_route(late.route_id, @opts)
  end

  # Answers each pull in full until the node names the sequence of this owner.
  defp pulls_until_named(sync, owner, seq, routes) do
    assert_receive {:pull, ^sync, known, ref}, 1_000

    if known[owner] == seq do
      []
    else
      send(sync, {:owner, self(), owner, seq, []})
      send(sync, {:delta, owner, seq, routes, []})
      send(sync, {:complete, self(), owner, ref})
      [known | pulls_until_named(sync, owner, seq, routes)]
    end
  end

  test "subscribers learn of a replaced grant, not of a new or repeated one", ctx do
    :ok = RouteSync.subscribe(self(), @opts)
    id = ctx.route.route_id
    {:ok, _} = RouteSync.put_route(ctx.route, @opts)
    refute_receive {:mesh_route_changed, _}, 20
    {:ok, _} = RouteSync.put_route(%{ctx.route | route_epoch: 2}, @opts)
    assert_receive {:mesh_route_changed, ^id}
  end
end
