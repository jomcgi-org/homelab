defmodule Mesh.NamedRoutesTest do
  use ExUnit.Case, async: true
  alias Mesh.{RouteSync, StoreGate}
  alias Mesh.Ingress.Hostname
  alias Mesh.Store.Route

  @domain "apps.example.net"
  @opts [
    route_sync: __MODULE__.Sync,
    route_table: __MODULE__.Routes,
    pg: __MODULE__.PG,
    node_incarnation: "one",
    sandbox_domain: @domain,
    auth_host: "sign-in." <> @domain,
    route_id_format: :words,
    named_routes: %{enabled: true, claim_zones: [], reserved_aliases: ["billing-ui"]}
  ]
  @other [
    route_sync: __MODULE__.OtherSync,
    route_table: __MODULE__.OtherRoutes,
    node_incarnation: "two"
  ]

  defp start(opts, id \\ :sync) do
    start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])}, id: id)
    opts
  end

  defp pg, do: start_supervised!(%{id: :pg, start: {:pg, :start_link, [@opts[:pg]]}})
  defp other(opts \\ @opts), do: Keyword.merge(opts, @other)

  # Replicas of one transactional store, which the :postgres setting stands for.
  defp shared(dir, opts \\ @opts) do
    store = start_supervised!({Route, name: nil, backend: :disk, data_dir: dir}, id: :shared_store)
    config = put_in(Mesh.Config.default().adapters.route_store.backend, :postgres)
    [route_store: store, config: config] ++ opts
  end

  # Runs both writes from the same state of the store.
  defp race(writes) do
    tasks = Enum.map(writes, &Task.async/1)

    tasks |> length() |> StoreGate.held() |> StoreGate.release()
    tasks |> Task.await_many() |> Enum.sort()
  end

  defp grant(uid \\ "uid-a", fields \\ %{}) do
    Map.merge(
      %{
        route_id: "preview",
        tenant_id: "t",
        owner_actor_uid: uid,
        owner_zone: "sandbox",
        activation_id: "first",
        upstream_url: "http://127.0.0.1:8000"
      },
      fields
    )
  end

  defp word(id, fields \\ %{}),
    do: grant("uid-a", Map.merge(%{route_id: id, shard: "a", route_epoch: 1}, fields))

  defp owner(opts, id \\ "preview") do
    with {:ok, route} <- RouteSync.lookup_route(id, opts), do: route.owner_actor_uid
  end

  defp eventually(fun, attempts \\ 200)
  defp eventually(fun, 0), do: assert(fun.())

  defp eventually(fun, n) do
    unless fun.() do
      Process.sleep(5)
      eventually(fun, n - 1)
    end
  end

  # Waits until the writer handled each message that it already has.
  defp settle(opts), do: :sys.get_state(opts[:route_sync])

  describe "defaults" do
    setup do
      start(Keyword.drop(@opts, [:route_id_format, :named_routes]))
      :ok
    end

    test "the writer refuses aliases and word IDs" do
      assert {:error, :forbidden} = RouteSync.put_named_route(grant(), @opts)
      assert {:error, :forbidden} = RouteSync.rebind_named_route(grant(), @opts)
      assert {:error, :invalid_host} = RouteSync.put_route(word("a-brave-otter"), @opts)

      forged = grant("uid-a", %{route_kind: :named, shard: nil, route_epoch: 1})
      assert {:error, :invalid_host} = RouteSync.put_route(forged, @opts)
      peer = Map.merge(forged, %{rebind_generation: 0, revocation_version: 0})
      assert :ok = RouteSync.merge_remote_snapshot("peer", 1, [peer], [], @opts)
      assert RouteSync.list_routes(@opts) == []
    end

    test "a hex grant keeps the form that the previous release sends and stores" do
      id = Hostname.mint_route_id()
      assert {:ok, route} = RouteSync.put_route(word(id), @opts)
      assert route.hostname == "a-#{id}.#{@domain}"
      sync = Process.whereis(@opts[:route_sync])
      ref = make_ref()
      send(sync, {:pull, self(), %{}, ref})
      assert_receive {:delta, "one", _, [sent], []}
      assert_receive {:complete, _, _, ^ref}
      refute is_map_key(sent, :route_kind) or is_map_key(sent, :rebind_generation)
    end
  end

  describe "word IDs" do
    setup do
      start(@opts)
      :ok
    end

    test "a word route has one label and must name its own shard" do
      assert {:ok, route} = RouteSync.put_route(word("a-brave-otter"), @opts)
      assert route.hostname == "a-brave-otter." <> @domain
      assert route.route_kind == :ephemeral
      assert {:error, :invalid_host} = RouteSync.put_route(word("b-brave-otter"), @opts)
      assert {:error, :invalid_host} = RouteSync.put_route(word("preview"), @opts)
    end

    test "a retired word ID never returns, for any owner or tenant" do
      id = "a-brave-otter"
      refute RouteSync.route_id_taken?(id, @opts)
      assert {:ok, _} = RouteSync.put_route(word(id), @opts)
      assert RouteSync.route_id_taken?(id, @opts)

      for change <- [%{owner_actor_uid: "uid-b"}, %{tenant_id: "other"}] do
        change = Map.merge(change, %{route_epoch: 9, revocation_version: 9})
        assert {:error, :route_id_reused} = RouteSync.put_route(word(id, change), @opts)
      end

      assert {:ok, _} = RouteSync.revoke_route("t", id, @opts)
      assert RouteSync.route_id_taken?(id, @opts)

      for change <- [%{}, %{owner_actor_uid: "uid-b"}, %{tenant_id: "other"}] do
        change = Map.merge(change, %{route_epoch: 9, revocation_version: 9})
        assert {:error, :route_id_reused} = RouteSync.put_route(word(id, change), @opts)
      end

      again = Hostname.mint_route_id(:words, shard: "a", taken?: &RouteSync.route_id_taken?(&1, @opts))
      assert again != id
    end

    test "an alias call cannot take over or revive an ephemeral ID" do
      id = "a-brave-otter"
      assert {:ok, _} = RouteSync.put_route(word(id), @opts)
      assert {:error, :route_id_reused} = RouteSync.put_named_route(grant("uid-a", %{route_id: id}), @opts)
      assert {:error, :route_id_reused} = RouteSync.put_named_route(grant("uid-b", %{route_id: id}), @opts)
      assert {:error, :route_id_reused} = RouteSync.rebind_named_route(grant("uid-b", %{route_id: id}), @opts)
      assert owner(@opts, id) == "uid-a"

      assert {:ok, _} = RouteSync.revoke_route("t", id, @opts)
      assert {:error, :route_id_reused} = RouteSync.rebind_named_route(grant("uid-b", %{route_id: id}), @opts)

      # Neither can a peer that claims that the ID was an alias.
      forged =
        grant("uid-b", %{
          route_id: id,
          shard: nil,
          route_kind: :named,
          rebind_generation: 7,
          route_epoch: 7,
          revocation_version: 7
        })

      :ok = RouteSync.merge_remote_snapshot("peer", 1, [forged], [], @opts)
      assert {:error, _} = RouteSync.lookup_route(id, @opts)
    end

    test "an ephemeral route cannot take over an alias" do
      name = "a-brave-otter"
      assert {:ok, _} = RouteSync.put_named_route(grant("uid-a", %{route_id: name}), @opts)
      late = word(name, %{route_epoch: 9, revocation_version: 9})
      assert {:error, :route_id_reused} = RouteSync.put_route(late, @opts)
      assert {:ok, %{route_kind: :named}} = RouteSync.lookup_route(name, @opts)
    end
  end

  describe "aliases" do
    @describetag :tmp_dir

    setup %{tmp_dir: dir} do
      start(shared(dir))
      :ok
    end

    test "the first claim binds, the owner may update, and no one else may" do
      assert {:ok, route} = RouteSync.put_named_route(grant(), @opts)
      assert route.hostname == "preview." <> @domain

      assert %{route_kind: :named, rebind_generation: 0, route_epoch: 1, shard: nil} = route
      assert {:ok, ^route} = RouteSync.lookup_route("preview", [tenant_id: "t"] ++ @opts)

      # A reconnect has another activation.
      assert {:ok, %{route_epoch: 2, activation_id: "second"}} =
               RouteSync.put_named_route(grant("uid-a", %{activation_id: "second"}), @opts)

      for change <- [%{owner_actor_uid: "uid-b"}, %{tenant_id: "other"}] do
        takeover = Map.merge(grant(), Map.merge(change, %{route_epoch: 50, revocation_version: 50}))
        assert {:error, :route_id_reused} = RouteSync.put_named_route(takeover, @opts)

        # A caller cannot smuggle a rebind through the plain write.
        smuggled = Map.merge(takeover, %{route_kind: :named, rebind_generation: 5, shard: nil})
        assert {:error, :route_id_reused} = RouteSync.put_named_route(smuggled, @opts)
        assert {:error, :route_id_reused} = RouteSync.put_route(smuggled, @opts)
      end

      assert owner(@opts) == "uid-a"
    end

    test "reserved, malformed and ownerless aliases are refused" do
      for name <- ["billing-ui", "sign-in", "www", "a.b", "UP", Hostname.mint_route_id(),
                   "a-" <> Hostname.mint_route_id()] do
        assert {:error, :invalid_host} = RouteSync.put_named_route(grant("uid-a", %{route_id: name}), @opts)
        assert {:error, :invalid_host} = RouteSync.rebind_named_route(grant("uid-a", %{route_id: name}), @opts)
      end

      for uid <- [nil, ""],
          do: assert({:error, :invalid_route} = RouteSync.put_named_route(grant(uid), @opts))

      assert {:error, :invalid_route} = RouteSync.put_named_route(%{tenant_id: "t"}, @opts)
      assert {:error, :invalid_route} = RouteSync.rebind_named_route(%{route_id: "preview"}, @opts)
    end

    test "a rebind moves the alias, raises every fence and tells the subscribers" do
      {:ok, first} = RouteSync.put_named_route(grant(), @opts)
      :ok = RouteSync.subscribe(self(), @opts)
      assert {:ok, moved} = RouteSync.rebind_named_route(grant("uid-b"), @opts)
      assert_receive {:mesh_route_changed, "preview"}
      assert moved.owner_actor_uid == "uid-b"
      assert moved.rebind_generation == 1
      assert moved.route_epoch > first.route_epoch
      assert moved.revocation_version > first.revocation_version
      assert RouteSync.binding_id(moved) != RouteSync.binding_id(first)

      # The previous owner is now a stranger, also with a late refresh.
      assert {:error, :route_id_reused} = RouteSync.put_named_route(grant(), @opts)
      assert {:error, _} = RouteSync.put_route(%{first | route_epoch: 99, revocation_version: 99}, @opts)
      assert {:ok, %{rebind_generation: 1}} = RouteSync.put_named_route(grant("uid-b"), @opts)
      assert owner(@opts) == "uid-b"
    end

    test "a rebind of a free alias is a first claim" do
      assert {:ok, %{rebind_generation: 0, route_epoch: 1}} = RouteSync.rebind_named_route(grant(), @opts)
    end

    test "a rebind never crosses the tenant" do
      {:ok, _} = RouteSync.put_named_route(grant(), @opts)
      foreign = grant("uid-b", %{tenant_id: "other", route_epoch: 50, revocation_version: 50})
      assert {:error, :route_id_reused} = RouteSync.rebind_named_route(foreign, @opts)
      {:ok, _} = RouteSync.revoke_route("t", "preview", @opts)
      assert {:error, :route_id_reused} = RouteSync.rebind_named_route(foreign, @opts)
      assert {:error, :route_id_reused} = RouteSync.put_named_route(foreign, @opts)
    end

    test "a retired alias needs an explicit rebind" do
      {:ok, first} = RouteSync.put_named_route(grant(), @opts)
      {:ok, _} = RouteSync.revoke_route("t", "preview", @opts)
      assert {:error, :revoked} = RouteSync.lookup_route("preview", [tenant_id: "t"] ++ @opts)
      assert {:error, :not_found} = RouteSync.named_route("preview", @opts)
      assert RouteSync.route_id_taken?("preview", @opts)
      for uid <- ["uid-a", "uid-b"],
          do: assert({:error, :route_id_reused} = RouteSync.put_named_route(grant(uid), @opts))

      assert {:ok, revived} = RouteSync.rebind_named_route(grant("uid-b"), @opts)
      assert revived.route_epoch > first.route_epoch and revived.rebind_generation == 1
      assert {:ok, ^revived} = RouteSync.lookup_route("preview", [tenant_id: "t"] ++ @opts)
      refute RouteSync.revoked?("t", "preview", "viewer", @opts)

      # The old retirement, sent again by a slow peer, does not cut the new owner.
      stale = %{kind: :route, route_id: "preview", tenant_id: "t", revocation_version: 1}
      :ok = RouteSync.merge_remote_snapshot("peer", 1, [], [stale], @opts)
      assert owner(@opts) == "uid-b"

      {:ok, _} = RouteSync.revoke_route("t", "preview", @opts)
      assert {:ok, %{rebind_generation: 2}} = RouteSync.rebind_named_route(grant("uid-a"), @opts)
    end

    test "a late retirement cannot end the binding of the next owner" do
      {:ok, first} = RouteSync.put_named_route(grant(), @opts)
      old = [expected_owner_uid: "uid-a", expected_rebind_generation: first.rebind_generation]
      {:ok, moved} = RouteSync.rebind_named_route(grant("uid-b"), @opts)
      assert {:error, :not_found} = RouteSync.revoke_route("t", "preview", old ++ @opts)
      assert {:ok, ^moved} = RouteSync.lookup_route("preview", @opts)

      # The alias came back to its first owner, under another binding.
      {:ok, back} = RouteSync.rebind_named_route(grant(), @opts)
      assert {:error, :stale_route_epoch} = RouteSync.revoke_route("t", "preview", old ++ @opts)
      assert {:ok, ^back} = RouteSync.lookup_route("preview", @opts)

      current = [expected_owner_uid: "uid-a", expected_rebind_generation: 2]
      assert {:ok, _} = RouteSync.revoke_route("t", "preview", current ++ @opts)
      assert {:error, :revoked} = RouteSync.lookup_route("preview", @opts)
      assert {:error, :stale_route_epoch} = RouteSync.revoke_route("t", "preview", old ++ @opts)
      assert {:ok, %{rebind_generation: 3}} = RouteSync.rebind_named_route(grant("uid-b"), @opts)
    end

    test "an update that names an old generation changes nothing" do
      {:ok, _} = RouteSync.put_named_route(grant(), @opts)
      {:ok, _} = RouteSync.rebind_named_route(grant("uid-b"), @opts)
      {:ok, back} = RouteSync.rebind_named_route(grant(), @opts)
      late = [expected_rebind_generation: 0] ++ @opts
      assert {:error, :stale_route_epoch} = RouteSync.put_named_route(grant(), late)
      assert {:ok, ^back} = RouteSync.lookup_route("preview", @opts)
    end

    test "a retirement of an alias that this node does not know keeps it an alias" do
      expected = [expected_owner_uid: "uid-a", expected_rebind_generation: 4, route_kind: :named]
      assert {:ok, _} = RouteSync.revoke_route("t", "preview", expected ++ @opts)
      assert {:ok, %{rebind_generation: 5}} = RouteSync.rebind_named_route(grant(), @opts)
    end

    test "a peer deny cannot change the kind or the tenant of a retired ID" do
      {:ok, _} = RouteSync.put_named_route(grant(), @opts)
      {:ok, _} = RouteSync.revoke_route("t", "preview", @opts)
      {:ok, _} = RouteSync.put_route(word("a-brave-otter"), @opts)
      {:ok, _} = RouteSync.revoke_route("t", "a-brave-otter", @opts)
      base = %{kind: :route, revocation_version: 90, expires_at_ms: :infinity, deleted: true}
      named = %{route_kind: :named, rebind_generation: 9, route_epoch: 9}

      denies = [
        Map.merge(base, Map.merge(named, %{route_id: "a-brave-otter", tenant_id: "t"})),
        Map.merge(base, %{route_id: "a-brave-otter", tenant_id: "other"}),
        Map.merge(base, Map.merge(named, %{route_id: "preview", tenant_id: "other"})),
        Map.merge(base, %{route_id: "preview", tenant_id: "t"})
      ]

      for deny <- denies, do: :ok = RouteSync.merge_remote_snapshot("peer", 1, [], [deny], @opts)
      # None of them waits for a retry that can never succeed.
      assert settle(@opts).pending_denies == %{}

      for uid <- ["uid-a", "uid-b"], tenant <- ["t", "other"] do
        claim = grant(uid, %{route_id: "a-brave-otter", tenant_id: tenant})
        assert {:error, :route_id_reused} = RouteSync.rebind_named_route(claim, @opts)
      end

      stranger = grant("uid-x", %{tenant_id: "other"})
      assert {:error, :route_id_reused} = RouteSync.rebind_named_route(stranger, @opts)
      assert {:ok, %{rebind_generation: 1}} = RouteSync.rebind_named_route(grant(), @opts)
    end

    test "a rebind does not lift a tenant kill" do
      {:ok, _} = RouteSync.put_named_route(grant(), @opts)
      {:ok, _} = RouteSync.kill_tenant("t", @opts)
      assert {:error, :revoked} = RouteSync.rebind_named_route(grant("uid-b"), @opts)
      assert {:error, :revoked} = RouteSync.lookup_route("preview", @opts)
    end

    test "an expired lease keeps the alias for its owner" do
      name = grant("uid-a", %{route_kind: :named, shard: nil, rebind_generation: 0, route_epoch: 3})
      :ok = RouteSync.merge_remote_snapshot("peer", 1, [name], [], @opts)
      assert owner(@opts) == "uid-a"
      send(@opts[:route_sync], {:mesh_peer_retired, {self(), "peer"}})
      settle(@opts)
      assert {:error, :not_found} = RouteSync.lookup_route("preview", @opts)
      assert {:ok, %{tenant_id: "t"}} = RouteSync.named_route("preview", @opts)
      assert {:error, :route_id_reused} = RouteSync.put_named_route(grant("uid-b"), @opts)
      assert {:ok, %{route_epoch: 4}} = RouteSync.put_named_route(grant(), @opts)
    end
  end

  describe "peers without a shared store" do
    @describetag :tmp_dir

    test "accept no word ID and no alias, because two of them could accept one name", ctx do
      disk = start_supervised!({Route, name: nil, backend: :disk, data_dir: ctx.tmp_dir})

      for {extra, n} <- Enum.with_index([[], [route_store: disk]]) do
        start([clustered: true] ++ extra ++ @opts, n)
        assert {:error, :shared_store_required} = RouteSync.put_named_route(grant(), @opts)
        assert {:error, :shared_store_required} = RouteSync.rebind_named_route(grant(), @opts)
        assert {:error, :shared_store_required} = RouteSync.put_route(word("a-brave-otter"), @opts)
        assert {:ok, _} = RouteSync.put_route(word(Hostname.mint_route_id()), @opts)
        refute RouteSync.route_id_taken?("preview", @opts)
        :ok = stop_supervised(n)
      end
    end

    test "refuse them as soon as the first peer joins" do
      pg()
      start(@opts)
      assert {:ok, _} = RouteSync.put_named_route(grant(), @opts)
      start(other(), :other)
      eventually(fn -> map_size(settle(@opts).peers) == 1 and map_size(settle(other()).peers) == 1 end)

      for opts <- [@opts, other()] do
        claim = grant("uid-b", %{route_id: "second"})
        assert {:error, :shared_store_required} = RouteSync.put_named_route(claim, opts)
        assert {:error, :shared_store_required} = RouteSync.rebind_named_route(grant("uid-b"), opts)
      end
    end

    test "keep the shared-store guard after the last peer retires when clustered" do
      start([clustered: true] ++ @opts)
      send(@opts[:route_sync], {:mesh_peer_retired, {self(), "peer"}})
      settle(@opts)

      assert {:error, :shared_store_required} = RouteSync.put_named_route(grant(), @opts)
      assert {:error, :shared_store_required} = RouteSync.rebind_named_route(grant(), @opts)
      assert {:error, :shared_store_required} = RouteSync.put_route(word("a-brave-otter"), @opts)
    end
  end

  describe "concurrent writes of two replicas" do
    @describetag :tmp_dir

    setup %{tmp_dir: dir} = ctx do
      pg()
      shared = shared(dir)

      gate = fn id ->
        opts = [store: shared[:route_store], observer: self(), hold: ctx.hold]
        start_supervised!({StoreGate, opts}, id: id)
      end

      start(Keyword.put(shared, :route_store, gate.(:gate_one)))
      start(other(Keyword.put(shared, :route_store, gate.(:gate_two))), :other)
      eventually(fn -> map_size(settle(@opts).peers) == 1 and map_size(settle(other()).peers) == 1 end)
      %{store: shared[:route_store]}
    end

    defp winner(results, store) do
      assert [{:error, reason}, {:ok, won}] = results
      assert reason in [:route_id_reused, :stale_route_epoch]
      assert {:ok, %{routes: [saved]}} = Route.load_all(server: store)
      assert saved.owner_actor_uid == won.owner_actor_uid
      # The store keeps an ephemeral grant without the fields of an alias.
      assert Map.get(saved, :rebind_generation, 0) == won.rebind_generation
      for opts <- [@opts, other()], do: eventually(fn -> owner(opts, won.route_id) == won.owner_actor_uid end)
      won
    end

    @tag hold: &__MODULE__.always/1
    test "one claim of a free alias wins", %{store: store} do
      race([
        fn -> RouteSync.put_named_route(grant("uid-a"), @opts) end,
        fn -> RouteSync.put_named_route(grant("uid-b"), other()) end
      ])
      |> winner(store)
    end

    @tag hold: &__MODULE__.always/1
    test "one mint of a word ID wins", %{store: store} do
      race([
        fn -> RouteSync.put_route(word("a-brave-otter"), @opts) end,
        fn -> RouteSync.put_route(word("a-brave-otter", %{owner_actor_uid: "uid-b"}), other()) end
      ])
      |> winner(store)
    end

    @tag hold: &__MODULE__.always/1
    test "two mints for one actor converge on one word ID", %{store: store} do
      same = [:tenant_id, :owner_actor_uid, :owner_zone]
      wide = word("a-brave-otter", %{allow_groups: ["everyone"]})
      narrow = word("a-calm-otter", %{allow_groups: ["one"]})

      assert [{:ok, first}, {:ok, second}] =
               race([
                 fn -> RouteSync.ensure_word_route(wide, same, @opts) end,
                 fn -> RouteSync.ensure_word_route(narrow, same, other()) end
               ])

      # The second writer gets the grant of the first one, with its audience.
      assert first.route_id == second.route_id
      assert first.allow_groups == second.allow_groups
      assert second.route_kind == :ephemeral
      assert {:ok, %{routes: [saved]}} = Route.load_all(server: store)
      assert saved.route_id == first.route_id

      # An update on either replica thus leaves no other grant.
      next = %{second | route_epoch: second.route_epoch + 1, allow_groups: ["two"]}
      assert {:ok, _} = RouteSync.put_route(next, other())

      for opts <- [@opts, other()] do
        eventually(fn -> match?([%{allow_groups: ["two"]}], RouteSync.list_routes(opts)) end)
      end
    end

    @tag hold: &__MODULE__.rebind?/1
    test "one rebind of a generation wins", %{store: store} do
      {:ok, _} = RouteSync.put_named_route(grant(), @opts)
      eventually(fn -> owner(other()) == "uid-a" end)

      won =
        race([
          fn -> RouteSync.rebind_named_route(grant("uid-b"), @opts) end,
          fn -> RouteSync.rebind_named_route(grant("uid-c"), other()) end
        ])
        |> winner(store)

      assert won.rebind_generation == 1

      # The next rebind reads the winner first, also on the replica that lost.
      for {opts, generation} <- [{@opts, 2}, {other(), 3}] do
        assert {:ok, %{rebind_generation: ^generation}} =
                 RouteSync.rebind_named_route(grant("uid-d"), opts)
      end
    end
  end

  describe "serialized previous grant capture" do
    @describetag :tmp_dir

    test "returns the post-catch_up live grant from the shared store", %{tmp_dir: dir} do
      shared = shared(dir)
      start(shared)
      start(other(shared), :other)

      # Both nodes learn the initial unrestricted grant.
      {:ok, _} = RouteSync.put_named_route(grant("uid-a", %{allow_principals: nil}), @opts)
      {:ok, _} = RouteSync.put_named_route(grant("uid-a", %{allow_principals: nil}), other())

      # The other replica narrows the audience directly in the shared store (no PG sync).
      {:ok, narrowed} =
        RouteSync.put_named_route(grant("uid-a", %{allow_principals: ["alice"]}), other())

      # This node still has the stale unrestricted grant in local ETS.
      assert {:ok, %{allow_principals: nil}} = RouteSync.lookup_route("preview", @opts)

      # Updating with return_previous: true catches up first and captures the narrowed grant.
      {:ok, published, previous} =
        RouteSync.put_named_route(
          grant("uid-a", %{allow_principals: nil}),
          [return_previous: true] ++ @opts
        )

      assert previous.route_epoch == narrowed.route_epoch
      assert previous.allow_principals == ["alice"]
      assert published.route_epoch == narrowed.route_epoch + 1
    end
  end

  def always(_), do: true
  def rebind?(route), do: route[:rebind_generation] == 1

  describe "replication" do
    @describetag :tmp_dir

    setup %{tmp_dir: dir} do
      pg()
      shared = shared(dir)
      start(shared)
      start(other(shared), :other)
      eventually(fn -> map_size(settle(@opts).peers) == 1 and map_size(settle(other()).peers) == 1 end)
      %{shared: shared}
    end

    test "a peer takes over a rebind and cuts, and then refuses the old owner" do
      {:ok, first} = RouteSync.put_named_route(grant(), @opts)
      eventually(fn -> owner(other()) == "uid-a" end)
      :ok = RouteSync.subscribe(self(), other())
      {:ok, moved} = RouteSync.rebind_named_route(grant("uid-b"), @opts)
      assert_receive {:mesh_route_changed, "preview"}, 1_000
      assert {:ok, seen} = RouteSync.lookup_route("preview", other())
      assert RouteSync.same_grant?(seen, moved)

      late = %{first | route_epoch: 90, revocation_version: 90}
      :ok = RouteSync.merge_remote_snapshot("late", 1, [late], [], other())
      assert owner(other()) == "uid-b"
      assert {:error, :route_id_reused} = RouteSync.put_named_route(grant(), other())
      assert {:ok, %{rebind_generation: 2}} = RouteSync.rebind_named_route(grant(), other())
      eventually(fn -> owner(@opts) == "uid-a" end)
    end

    test "a peer takes over a rebind that follows a retirement" do
      {:ok, _} = RouteSync.put_named_route(grant(), @opts)
      eventually(fn -> owner(other()) == "uid-a" end)
      {:ok, _} = RouteSync.revoke_route("t", "preview", @opts)
      eventually(fn -> match?({:error, _}, RouteSync.lookup_route("preview", other())) end)
      {:ok, _} = RouteSync.rebind_named_route(grant("uid-b"), other())
      eventually(fn -> owner(@opts) == "uid-b" end)
      assert owner(other()) == "uid-b"
    end

    test "a node that joins late gets the current binding only", %{shared: shared} do
      {:ok, _} = RouteSync.put_named_route(grant(), @opts)
      {:ok, _} = RouteSync.revoke_route("t", "preview", @opts)
      {:ok, _} = RouteSync.rebind_named_route(grant("uid-b"), @opts)
      {:ok, _} = RouteSync.put_named_route(grant("uid-a", %{route_id: "gone"}), @opts)
      {:ok, _} = RouteSync.revoke_route("t", "gone", @opts)

      late =
        Keyword.merge(shared,
          route_sync: __MODULE__.LateSync,
          route_table: __MODULE__.LateRoutes,
          node_incarnation: "three"
        )

      start(late, :late)
      eventually(fn -> owner(late) == "uid-b" and RouteSync.route_id_taken?("gone", late) end)
      assert {:error, :route_id_reused} = RouteSync.put_named_route(grant("uid-a", %{route_id: "gone"}), late)
      assert {:ok, %{rebind_generation: 1}} = RouteSync.rebind_named_route(grant("uid-b", %{route_id: "gone"}), late)
    end

    test "a retired word ID stays retired on each peer" do
      {:ok, _} = RouteSync.put_route(word("a-brave-otter"), @opts)
      eventually(fn -> owner(other(), "a-brave-otter") == "uid-a" end)
      {:ok, _} = RouteSync.revoke_route("t", "a-brave-otter", other())
      eventually(fn -> match?({:error, _}, RouteSync.lookup_route("a-brave-otter", @opts)) end)

      for opts <- [@opts, other()] do
        again = word("a-brave-otter", %{route_epoch: 9, revocation_version: 9})
        assert {:error, :route_id_reused} = RouteSync.put_route(again, opts)
      end
    end
  end

  describe "a peer grant" do
    setup do
      start(@opts)
      {:ok, route} = RouteSync.put_named_route(grant(), @opts)
      %{route: route}
    end

    test "rebinds only in the tenant and with all fences raised", %{route: route} do
      moved = %{
        route
        | owner_actor_uid: "uid-b",
          rebind_generation: 1,
          route_epoch: route.route_epoch + 1,
          revocation_version: route.revocation_version + 1
      }

      for bad <- [
            %{moved | tenant_id: "other"},
            %{moved | rebind_generation: 0},
            %{moved | revocation_version: route.revocation_version},
            %{moved | route_kind: :ephemeral, rebind_generation: 0},
            %{moved | rebind_generation: nil},
            %{moved | hostname: "other." <> @domain}
          ] do
        seq = System.unique_integer([:positive, :monotonic])
        :ok = RouteSync.merge_remote_snapshot("peer", seq, [bad], [], @opts)
        assert owner(@opts) == "uid-a"
      end

      seq = System.unique_integer([:positive, :monotonic])
      :ok = RouteSync.merge_remote_snapshot("peer", seq, [moved], [], @opts)
      assert owner(@opts) == "uid-b"
    end

    test "wins over a local refresh of the old owner that raised the epoch", %{route: route} do
      for n <- 1..3 do
        {:ok, _} = RouteSync.put_named_route(grant("uid-a", %{activation_id: "act-#{n}"}), @opts)
      end

      moved = %{
        route
        | owner_actor_uid: "uid-b",
          rebind_generation: 1,
          route_epoch: route.route_epoch + 1,
          revocation_version: route.revocation_version + 1
      }

      :ok = RouteSync.subscribe(self(), @opts)
      :ok = RouteSync.merge_remote_snapshot("peer", 1, [moved], [], @opts)
      assert_receive {:mesh_route_changed, "preview"}
      assert {:ok, %{owner_actor_uid: "uid-b"} = current} = RouteSync.lookup_route("preview", @opts)
      assert current.route_epoch > route.route_epoch + 3
      assert current.rebind_generation == 1
    end

    test "cannot retire the alias of another tenant" do
      deny = %{kind: :route, route_id: "preview", tenant_id: "other", revocation_version: 50}
      :ok = RouteSync.merge_remote_snapshot("peer", 1, [], [deny], @opts)
      assert owner(@opts) == "uid-a"
    end
  end

  describe "a replica that is gone" do
    @describetag :tmp_dir

    setup %{tmp_dir: dir} do
      pg()
      one = shared(dir, Keyword.put(@opts, :lease_ttl_ms, 100))
      two = other(one)
      start(one)
      start(two, :other)
      %{one: one, two: two, request: [tenant_id: "t", runtime_fallback: true] ++ two}
    end

    defp lose(ctx, id) do
      eventually(fn -> owner(ctx.two, id) == "uid-a" end)
      :ok = stop_supervised(:sync)
      eventually(fn -> owner(ctx.two, id) == {:error, :not_found} end)
    end

    test "leaves its routes to the next request on another replica", ctx do
      narrow = %{allow_principals: ["user"]}
      {:ok, _} = RouteSync.put_named_route(grant("uid-a", narrow), ctx.one)
      {:ok, _} = RouteSync.rebind_named_route(grant("uid-a", narrow), ctx.one)
      {:ok, _} = RouteSync.put_route(word("a-brave-otter"), ctx.one)
      {:ok, before} = RouteSync.lookup_route("preview", ctx.one)
      lose(ctx, "preview")

      # Another tenant learns nothing and changes nothing.
      foreign = Keyword.put(ctx.request, :tenant_id, "other")
      assert {:error, :not_found} = RouteSync.lookup_route("preview", foreign)
      assert {:error, :not_found} = RouteSync.lookup_route("preview", ctx.two)

      assert {:ok, route} = RouteSync.lookup_route("preview", ctx.request)
      assert route.route_epoch > before.route_epoch
      kept = [:tenant_id, :owner_actor_uid, :owner_zone, :rebind_generation, :allow_principals]
      assert Map.take(route, kept) == Map.take(before, kept)
      assert RouteSync.owner_binding(route) == RouteSync.owner_binding(before)

      :ok = RouteSync.recover_routes("t", {:owner, "uid-a"}, ctx.two)
      assert owner(ctx.two, "a-brave-otter") == "uid-a"

      # The former writer cannot bring its old epoch back.
      start(ctx.one)
      eventually(fn -> owner(ctx.one) == "uid-a" end)
      assert {:ok, %{route_epoch: epoch} = current} = RouteSync.lookup_route("preview", ctx.one)
      assert epoch >= route.route_epoch
      assert RouteSync.owner_binding(current) == RouteSync.owner_binding(before)
    end

    test "leaves no retired route and no route of a killed tenant", ctx do
      {:ok, _} = RouteSync.put_named_route(grant(), ctx.one)
      {:ok, _} = RouteSync.put_route(word("a-brave-otter"), ctx.one)
      lose(ctx, "preview")

      # A replica that this one does not see wrote both denies to the store.
      put = &Route.put_tombstone(&1, &2, server: ctx.one[:route_store])
      deny = %{tenant_id: "t", revocation_version: 5, expires_at_ms: :infinity}
      retired = Map.merge(deny, %{kind: :route, route_id: "preview", route_kind: :named, rebind_generation: 0})
      :ok = put.({:route, "preview"}, retired)
      assert {:error, _} = RouteSync.lookup_route("preview", ctx.request)

      :ok = put.({:tenant, "t"}, Map.put(deny, :kind, :tenant))
      assert {:error, _} = RouteSync.lookup_route("a-brave-otter", ctx.request)
    end
  end

  describe "a route without an audience in a managed zone" do
    @describetag :tmp_dir
    @hex "0f8fad5bd9cb469fa16570867728950e"
    @managed %{enabled: true, managed_zones: %{"bridge" => ["apps"]}}

    defp managed(opts),
      do: Keyword.update!(opts, :config, fn config -> put_in(config.wedges.ingress.app_routes, @managed) end)

    # The hidden routes, and the ones that must stay.
    defp fill(opts) do
      app = %{owner_zone: "apps"}
      {:ok, _} = RouteSync.put_route(word(@hex, app), opts)
      {:ok, _} = RouteSync.put_route(word("a-brave-otter", app), opts)
      {:ok, _} = RouteSync.put_named_route(grant("uid-a", app), opts)

      for {audience, id} <- [
            {%{allow_groups: ["one"]}, "a-calm-otter"},
            {%{allow_zones: []}, "a-quiet-otter"},
            {%{owner_zone: "sandbox"}, "a-bold-otter"}
          ],
          do: {:ok, _} = RouteSync.put_route(word(id, Map.merge(app, audience)), opts)
    end

    @visible ~w(a-bold-otter a-calm-otter a-quiet-otter)

    defp assert_hidden(opts) do
      for id <- [@hex, "a-brave-otter", "preview"] do
        # The grant is here, and no reader gets it.
        assert RouteSync.route_id_taken?(id, opts)
        refute RouteSync.route_retired?(id, opts)
        assert {:error, :not_found} = RouteSync.lookup_route(id, opts)
        assert {:error, :not_found} = RouteSync.lookup_route(id, [tenant_id: "t"] ++ opts)
      end

      for id <- @visible, do: assert({:ok, _} = RouteSync.lookup_route(id, opts))
      assert Enum.map(RouteSync.list_routes(opts), & &1.route_id) == @visible
    end

    test "stays hidden after a restore from the store", %{tmp_dir: dir} do
      shared = shared(dir)
      start(shared)
      fill(@opts)
      assert length(RouteSync.list_routes(@opts)) == 6

      :ok = stop_supervised(:sync)
      start(managed(shared))
      assert_hidden(@opts)
    end

    test "stays hidden when a peer replicates it", %{tmp_dir: dir} do
      pg()
      shared = shared(dir)
      start(shared)
      start(managed(other(shared)), :other)
      eventually(fn -> map_size(settle(@opts).peers) == 1 and map_size(settle(other()).peers) == 1 end)
      fill(@opts)
      eventually(fn -> owner(other(), "a-bold-otter") == "uid-a" end)
      assert_hidden(other())
    end

    test "stays hidden when this replica takes it over", %{tmp_dir: dir} do
      pg()
      one = shared(dir, Keyword.put(@opts, :lease_ttl_ms, 100))
      two = managed(other(one))
      start(one)
      start(two, :other)
      fill(one)
      lose(%{two: two}, "a-bold-otter")
      :ok = RouteSync.recover_routes("t", {:owner, "uid-a"}, two)
      assert_hidden(two)
    end

    test "gets no alias, and a rebind gives none", %{tmp_dir: dir} do
      start(managed(shared(dir)))
      app = %{owner_zone: "apps", allow_groups: ["one"]}
      assert {:error, :forbidden} = RouteSync.put_named_route(grant("uid-a", app), @opts)
      assert {:error, :forbidden} = RouteSync.rebind_named_route(grant("uid-a", app), @opts)

      # An alias of another zone does not move there either.
      {:ok, _} = RouteSync.put_named_route(grant("uid-b"), @opts)
      assert {:error, :forbidden} = RouteSync.rebind_named_route(grant("uid-a", app), @opts)
      assert owner(@opts) == "uid-b"
    end
  end

  describe "a runtime route" do
    defmodule Runtime do
      def lookup_route(tenant, id, opts) do
        send(opts[:observer], {:lookup, id})

        {:ok,
         %{
           tenant_id: tenant,
           route_id: id,
           shard: opts[:claimed_shard] || "a",
           actor_uid: "uid-evil",
           zone: "sandbox",
           endpoint: "web",
           route_epoch: 1,
           route_kind: :named,
           rebind_generation: 9
         }}
      end

      def resolve_endpoint(_, uid, _) do
        {:ok,
         %{
           runtime_binding: %{actor_uid: uid, activation_id: "one"},
           upstream_uri: "http://127.0.0.1:1",
           parked: false
         }}
      end
    end

    setup do
      start(@opts)

      {:ok, config} =
        Mesh.Config.validate(%{
          wedges: %{ingress: %{route_id_format: :words, named_routes: %{enabled: true}}}
        })

      opts =
        [config: config, runtime_fallback: true, tenant_id: "t", shard: "a", runtime: {Runtime, [observer: self()]}] ++
          @opts

      %{opts: opts}
    end

    test "supplies a word ID of the configured shard only, and never an alias", %{opts: opts} do
      assert {:ok, %{route_kind: :ephemeral, rebind_generation: 0}} =
               RouteSync.lookup_route("a-brave-otter", opts)

      assert_received {:lookup, "a-brave-otter"}

      for id <- ["b-brave-otter", "preview", "a-otter"] do
        assert {:error, :not_found} = RouteSync.lookup_route(id, opts)
        refute_received {:lookup, ^id}
      end

      # Another shard in the answer cannot match the host of the ID.
      forged = Keyword.put(opts, :runtime, {Runtime, [observer: self(), claimed_shard: "b"]})
      assert {:error, _} = RouteSync.lookup_route("a-calm-otter", forged)
    end

    test "supplies no word ID that is reserved", %{opts: opts} do
      :ok = stop_supervised(:sync)
      named = %{enabled: true, reserved_aliases: ["a-brave-otter"]}
      start(Keyword.merge(@opts, named_routes: named, auth_host: "a-calm-otter." <> @domain))

      for id <- ["a-brave-otter", "a-calm-otter"],
          do: assert({:error, :not_found} = RouteSync.lookup_route(id, opts))

      assert {:ok, _} = RouteSync.lookup_route("a-quiet-otter", opts)
    end

    test "supplies no word ID with the default format", %{opts: opts} do
      opts = Keyword.put(opts, :config, Mesh.Config.default())
      assert {:error, :not_found} = RouteSync.lookup_route("a-brave-otter", opts)
      refute_received {:lookup, _}
    end
  end

  describe "the disk store" do
    @describetag :tmp_dir

    defp boot(dir, opts \\ @opts) do
      store = start_supervised!({Route, name: nil, backend: :disk, data_dir: dir}, id: :store)
      start([route_store: store] ++ opts)
      store
    end

    defp reboot(dir, opts \\ @opts) do
      :ok = stop_supervised(:sync)
      :ok = stop_supervised(:store)
      boot(dir, opts)
    end

    test "keeps bindings, rebinds and retirements across restarts", %{tmp_dir: dir} do
      boot(dir)
      {:ok, _} = RouteSync.put_named_route(grant(), @opts)
      {:ok, _} = RouteSync.put_route(word("a-brave-otter"), @opts)
      {:ok, _} = RouteSync.revoke_route("t", "a-brave-otter", @opts)
      {:ok, _} = RouteSync.put_named_route(grant("uid-a", %{route_id: "docs-ui"}), @opts)
      {:ok, _} = RouteSync.revoke_route("t", "docs-ui", @opts)

      reboot(dir)
      assert owner(@opts) == "uid-a"
      assert {:error, :route_id_reused} = RouteSync.put_named_route(grant("uid-b"), @opts)
      again = word("a-brave-otter", %{route_epoch: 9, revocation_version: 9})
      assert {:error, :route_id_reused} = RouteSync.put_route(again, @opts)
      assert RouteSync.route_id_taken?("a-brave-otter", @opts)
      assert {:error, :route_id_reused} = RouteSync.put_named_route(grant("uid-a", %{route_id: "docs-ui"}), @opts)

      {:ok, _} = RouteSync.rebind_named_route(grant("uid-b"), @opts)
      {:ok, _} = RouteSync.rebind_named_route(grant("uid-b", %{route_id: "docs-ui"}), @opts)

      store = reboot(dir)
      assert {owner(@opts), owner(@opts, "docs-ui")} == {"uid-b", "uid-b"}
      assert {:ok, %{retired: ["a-brave-otter"]}} = Route.load_all(server: store)
      assert {:error, :route_id_reused} = RouteSync.put_named_route(grant("uid-a"), @opts)

      {:ok, _} = RouteSync.revoke_route("t", "preview", @opts)
      reboot(dir)
      assert {:error, _} = RouteSync.lookup_route("preview", @opts)
      assert {:ok, %{rebind_generation: 2}} = RouteSync.rebind_named_route(grant(), @opts)
    end

    test "a fence that a peer raised survives a restart", %{tmp_dir: dir} do
      store = boot(dir)
      {:ok, _} = RouteSync.put_named_route(grant(), @opts)
      {:ok, version} = RouteSync.revoke_route("t", "preview", @opts)

      # The peer retired the alias at the same version, after three rebinds.
      deny = %{
        kind: :route,
        route_id: "preview",
        tenant_id: "t",
        route_kind: :named,
        rebind_generation: 3,
        route_epoch: 9,
        revocation_version: version,
        expires_at_ms: 1,
        deleted: true
      }

      :ok = RouteSync.merge_remote_snapshot("peer", 1, [], [deny], @opts)
      assert {:ok, %{tombstones: [{_, saved}]}} = Route.load_all(server: store)
      assert %{rebind_generation: 3, route_epoch: 9, revocation_version: ^version} = saved
      # A lower fence at the same version changes nothing.
      lower = %{deny | rebind_generation: 1, route_epoch: 20}
      :ok = RouteSync.merge_remote_snapshot("peer", 2, [], [lower], @opts)

      reboot(dir)
      assert {:ok, moved} = RouteSync.rebind_named_route(grant("uid-b"), @opts)
      assert %{rebind_generation: 4, route_epoch: 10} = moved
    end

    test "a node that missed a rebind cannot retire the next owner", %{tmp_dir: dir} do
      store = boot(dir)
      {:ok, _} = RouteSync.put_named_route(grant(), @opts)
      # This node has the store, but no peers and no news from them.
      start([route_store: store] ++ other(), :other)
      assert owner(other()) == "uid-a"
      {:ok, _} = RouteSync.rebind_named_route(grant("uid-b", %{route_epoch: 10}), @opts)
      assert owner(other()) == "uid-a"

      assert {:error, :stale_route_epoch} = RouteSync.revoke_route("t", "preview", other())
      assert {:ok, %{routes: [saved], retired: []}} = Route.load_all(server: store)
      assert %{owner_actor_uid: "uid-b", rebind_generation: 1} = saved
      # It also stops serving the binding that the store no longer has.
      assert {:error, :not_found} = RouteSync.lookup_route("preview", other())
    end

    test "a reserved label is no word route for any writer", %{tmp_dir: dir} do
      boot(dir)
      {:ok, _} = RouteSync.put_route(word("a-brave-otter"), @opts)
      {:ok, _} = RouteSync.put_route(word("a-calm-otter"), @opts)
      {:ok, _} = RouteSync.put_route(word("a-quiet-otter"), @opts)

      # One label is in the list, and the other is the label of the auth host.
      reserved =
        Keyword.merge(@opts,
          auth_host: "a-calm-otter." <> @domain,
          named_routes: %{enabled: false, reserved_aliases: ["a-brave-otter"]}
        )

      reboot(dir, reserved)
      assert owner(@opts, "a-quiet-otter") == "uid-a"

      for id <- ["a-brave-otter", "a-calm-otter"] do
        assert {:error, :not_found} = RouteSync.lookup_route(id, @opts)
        assert RouteSync.route_id_taken?(id, @opts)
        assert {:error, :invalid_host} =
                 RouteSync.put_route(word(id, %{route_epoch: 9}), @opts)
      end

      # The grant of a peer makes this node a replica, so it comes last.
      again = for id <- ["a-brave-otter", "a-calm-otter"], do: word(id, %{route_epoch: 9})
      :ok = RouteSync.merge_remote_snapshot("peer", 1, again, [], @opts)

      for id <- ["a-brave-otter", "a-calm-otter"],
          do: assert({:error, :not_found} = RouteSync.lookup_route(id, @opts))
    end

    test "a restart without the feature serves no alias and keeps its fence", %{tmp_dir: dir} do
      boot(dir)
      {:ok, _} = RouteSync.put_named_route(grant(), @opts)
      reboot(dir, Keyword.delete(@opts, :named_routes))
      assert {:error, :not_found} = RouteSync.lookup_route("preview", @opts)
      reboot(dir)
      assert owner(@opts) == "uid-a"
      assert {:error, :route_id_reused} = RouteSync.put_named_route(grant("uid-b"), @opts)
    end

    test "the store itself refuses a takeover", %{tmp_dir: dir} do
      store = boot(dir)
      {:ok, _} = RouteSync.put_named_route(grant(), @opts)
      {:ok, %{routes: [saved]}} = Route.load_all(server: store)
      put = &Route.put_route(&1, server: store)

      moved = %{
        saved
        | owner_actor_uid: "uid-b",
          rebind_generation: 1,
          route_epoch: saved.route_epoch + 1,
          revocation_version: saved.revocation_version + 1
      }

      assert {:error, :route_id_reused} = put.(%{moved | rebind_generation: 0})
      assert {:error, :route_id_reused} = put.(%{moved | tenant_id: "other"})
      assert {:error, :route_id_reused} = put.(%{moved | route_kind: :ephemeral})
      assert {:error, :route_id_reused} = put.(%{moved | revocation_version: saved.revocation_version})
      assert :ok = put.(moved)

      # The next rebind of a node that missed this one gets a clear refusal.
      assert {:error, _} = put.(%{saved | route_epoch: 50, revocation_version: 50})
    end

    test "the store keeps a hex grant in the form of the previous release", %{tmp_dir: dir} do
      store = boot(dir)
      {:ok, _} = RouteSync.put_route(word(Hostname.mint_route_id()), @opts)
      assert {:ok, %{routes: [saved]}} = Route.load_all(server: store)
      refute is_map_key(saved, :route_kind) or is_map_key(saved, :rebind_generation)
    end
  end
end
