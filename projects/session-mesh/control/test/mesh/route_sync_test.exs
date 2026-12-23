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
end
