defmodule Mesh.PolicyTest do
  use ExUnit.Case, async: true

  alias Mesh.{Audit, Policy, PolicyStore, Principal, Topic}

  @table :mesh_policy_test_snapshot

  setup do
    store = start_supervised!({PolicyStore, name: nil, table: @table})
    audit = start_supervised!({Audit, name: nil})
    args = [name: nil, store: store, table: @table, audit_server: audit]
    server = start_supervised!({Policy, args})

    %{
      opts: [server: server, table: @table, audit_server: audit],
      audit: audit,
      args: args,
      store: store
    }
  end

  defp principal(zone) do
    {:ok, principal} =
      Principal.from_verified(%{
        tenant_id: "t1",
        actor_id: "id-#{zone}",
        zone: zone,
        expires_at: DateTime.add(DateTime.utc_now(), 600)
      })

    principal
  end

  defp rule(from, to, caps), do: %{from_zone: from, to_zone: to, capabilities: caps}

  defp policy(version \\ 1) do
    %{
      version: version,
      tenants: %{
        "t1" => %{
          rules: [
            Map.put(rule("a", "b", [:discover, :notify, :ask]), :hidden_sender_alias, "guest")
          ],
          admin_zones: ["admin"],
          admin_groups: ["ops"],
          topic_join_rules: %{"a" => ["repo"]}
        }
      }
    }
  end

  test "MESH-2 requires verified principal fields and a complete optional runtime binding" do
    claims = %{
      "tenant_id" => "tenant",
      "actor_id" => "actor",
      "zone" => "worker",
      "expires_at" => "2030-01-01T00:00:00Z"
    }

    for key <- Map.keys(claims) do
      assert {:error, :invalid_principal} = Principal.from_verified(Map.delete(claims, key))
      assert {:error, :invalid_principal} = Principal.from_verified(Map.put(claims, key, " "))
    end

    for extra <- [
          %{groups: ["ok", 1]},
          %{groups: "ops"},
          %{attested_topics: [%{}]},
          %{runtime_binding: %{actor_uid: "uid"}},
          %{runtime_binding: false}
        ] do
      assert {:error, :invalid_principal} = Principal.from_verified(Map.merge(claims, extra))
    end

    assert {:ok, p} = Principal.from_verified(claims)
    assert {:ok, ^p} = Principal.from_verified(Map.put(claims, "runtime_binding", :null))
    assert Principal.actor_uid(p) == p.actor_id
    assert Principal.activation_id(p) == nil
    assert Principal.expired?(p, p.expires_at)
    refute Principal.expired?(p, DateTime.add(p.expires_at, -1))

    binding = %{"actor_uid" => "uid", "activation_id" => "act", "runtime_ref" => "runtime"}
    assert {:ok, runtime} = Principal.from_verified(Map.put(claims, "runtime_binding", binding))
    assert Principal.actor_uid(runtime) == "uid"
    assert Principal.activation_id(runtime) == "act"
  end

  test "MESH-2 attestation is tied to verified topics and claims respect each zone's join rules",
       %{opts: opts} do
    assert {:ok, _} = Policy.reload(policy(), opts)
    claims = Map.from_struct(principal("a"))

    {:ok, p} =
      Principal.from_verified(%{
        claims
        | attested_topics: [%{"kind" => "role", "key" => "reviewer"}]
      })

    assert [%Topic{source: :attested} = attested] = p.attested_topics
    assert Topic.to_map(attested) == %{kind: "role", key: "reviewer", source: "attested"}
    assert Policy.can_join_topic?(p, attested, opts)
    refute Policy.can_join_topic?(p, %{attested | key: "admin"}, opts)
    refute Policy.can_join_topic?(p, %{attested | source: :claimed}, opts)
    {:ok, repo} = Topic.new("repo", "org/app")
    assert Topic.to_map(repo).source == "claimed"
    assert Policy.can_join_topic?(p, repo, opts)
    refute Policy.can_join_topic?(p, %{repo | kind: "path"}, opts)
    refute Policy.can_join_topic?(%{p | expires_at: DateTime.utc_now()}, repo, opts)
    refute Policy.can_join_topic?(%{p | tenant_id: "other"}, repo, opts)

    for kind <- ["role", "service"] do
      refute Policy.can_join_topic?(principal("b"), %{repo | kind: kind}, opts)
    end

    assert {:error, :invalid_topic} = Topic.new("role", "", :claimed)
    assert {:error, :invalid_topic} = Topic.new("role", "admin", :unverified)
  end

  test "MESH-1 checks both tenant IDs before capabilities and expiry", %{opts: opts} do
    assert {:ok, _} = Policy.reload(policy(), opts)
    a = principal("a")
    other = %{principal("b") | tenant_id: "t2"}

    for cap <- [:discover, :notify, :ask, :route] do
      assert {:deny, :cross_tenant} = Policy.authorize(a, other, cap, opts)
      assert {:deny, :cross_tenant} = Policy.authorize(other, a, cap, opts)

      assert {:deny, :cross_tenant} =
               Policy.authorize(%{a | expires_at: DateTime.utc_now()}, other, cap, opts)
    end

    assert {:alias, "anonymous"} = Policy.sender_identity(a, other, opts)
  end

  test "MESH-3 grants only explicit directed capabilities and hides the sender without reverse discovery",
       %{opts: opts} do
    a = principal("a")
    b = principal("b")
    assert {:deny, :default_deny} = Policy.authorize(a, b, :ask, opts)
    assert {:ok, %{version: 1, warnings: []}} = Policy.reload(policy(), opts)

    for cap <- [:discover, :notify, :ask] do
      assert :allow = Policy.authorize(a, %{tenant_id: "t1", zone: "b"}, cap, opts)
      assert {:deny, :default_deny} = Policy.authorize(b, a, cap, opts)
    end

    assert {:deny, :default_deny} = Policy.authorize(a, b, :route, opts)

    assert {:deny, :expired} =
             Policy.authorize(%{a | expires_at: DateTime.utc_now()}, b, :ask, opts)

    assert {:alias, "guest"} = Policy.sender_identity(a, b, opts)
    assert {:alias, "anonymous"} = Policy.sender_identity(a, principal("c"), opts)
    assert {:visible, "id-b"} = Policy.sender_identity(b, a, opts)
  end

  test "bad pushes keep the last valid snapshot and never partially grant access", %{
    opts: opts,
    audit: audit
  } do
    bad =
      put_in(policy(2), [:tenants, "t1", :rules], [
        rule("b", "a", [:route]),
        rule("c", "d", [:unknown])
      ])

    assert {:error, :invalid_policy} = Policy.reload(bad, opts)
    assert Policy.version(opts) == 0
    assert :empty = PolicyStore.get_snapshot(@table)

    strings = Jason.decode!(Jason.encode!(policy()))
    assert {:ok, %{version: 1}} = Policy.reload(strings, opts)
    assert {:error, :stale_policy_version} = Policy.reload(strings, opts)

    for invalid <- [
          bad,
          nil,
          %{},
          %{version: 2, tenants: []},
          %{version: -1, tenants: %{}},
          Map.put(policy(2), "version", 3),
          put_in(policy(2), [:tenants, "t1", :admin_groups], "all"),
          put_in(policy(2), [:tenants, "t1", :topic_join_rules], %{"b" => [nil]}),
          put_in(policy(2), [:tenants, "t1", :rules], [rule("a", "b", []), rule("a", "b", [:ask])])
        ] do
      assert {:error, :invalid_policy} = Policy.reload(invalid, opts)
    end

    assert Policy.version(opts) == 1
    assert :allow = Policy.authorize(principal("a"), principal("b"), :ask, opts)
    assert {:deny, _} = Policy.authorize(principal("b"), principal("a"), :route, opts)
    assert {:ok, _} = Policy.reload(policy(3), opts)
    assert {:error, :stale_policy_version} = Policy.reload(policy(2), opts)

    assert [%{action: :policy_reload, policy_version: 1}, %{policy_version: 3}] =
             Audit.recent_events(audit)
  end

  test "warnings include multi-hop contradictions and never create implied grants", %{opts: opts} do
    rules = [
      rule("a", "b", [:ask, :discover]),
      rule("b", "c", [:ask]),
      rule("c", "d", [:ask]),
      rule("a", "c", [:notify])
    ]

    assert {:ok, %{warnings: warnings}} =
             Policy.reload(put_in(policy(), [:tenants, "t1", :rules], rules), opts)

    assert length(warnings) == 3
    assert Enum.any?(warnings, &String.contains?(&1, "transitive ask from a to c"))
    assert Enum.any?(warnings, &String.contains?(&1, "transitive ask from a to d"))
    assert {:deny, :default_deny} = Policy.authorize(principal("a"), principal("c"), :ask, opts)
  end

  test "ETS is protected and reads continue while the store is busy and the reloader restarts", %{
    opts: opts,
    store: store,
    args: args
  } do
    assert {:ok, _} = Policy.reload(policy(5), opts)
    assert {:ok, snapshot} = PolicyStore.get_snapshot(store)
    assert :ets.info(@table, :owner) == store
    assert :ets.info(@table, :heir) == store
    assert_raise ArgumentError, fn -> :ets.delete(@table, :snapshot) end
    stop_supervised!(Policy)
    :sys.suspend(store)

    try do
      assert {:ok, ^snapshot} = PolicyStore.get_snapshot(@table)
      assert :allow = Policy.authorize(principal("a"), principal("b"), :ask, opts)
    after
      :sys.resume(store)
    end

    reloader = start_supervised!({Policy, Keyword.put(args, :initial_policy, policy(1))})
    assert Policy.version(server: reloader) == 5
    assert :ok = PolicyStore.clear(store)
    assert :empty = PolicyStore.get_snapshot(@table)
    assert {:deny, _} = Policy.authorize(principal("a"), principal("b"), :ask, opts)
  end

  test "MESH-12 reload and explain fail closed while live authorization uses the last snapshot",
       %{opts: opts, audit: audit} do
    assert {:ok, _} = Policy.reload(policy(), opts)
    Audit.set_sink_status(:down, audit)
    assert {:error, :audit_unavailable} = Policy.reload(%{version: 2, tenants: %{}}, opts)
    assert {:error, :audit_unavailable} = Policy.explain(principal("admin"), "t1", "a", "b", opts)
    assert Policy.version(opts) == 1
    assert :allow = Policy.authorize(principal("a"), principal("b"), :ask, opts)
    stop_supervised!(Audit)
    assert {:error, :audit_unavailable} = Policy.reload(policy(2), opts)
    assert Policy.version(opts) == 1
  end

  test "MESH-1 and MESH-12 explain requires a live tenant admin and audits each successful report",
       %{opts: opts, audit: audit} do
    assert {:ok, _} = Policy.reload(policy(), opts)
    admin = principal("admin")

    for denied <- [
          principal("a"),
          %{admin | tenant_id: "t2"},
          %{admin | expires_at: DateTime.utc_now()}
        ] do
      assert {:error, :forbidden} = Policy.explain(denied, "t1", "a", "b", opts)
    end

    assert {:error, :cross_tenant} =
             Policy.explain(admin, "t1", "a", %{tenant_id: "other", zone: "b"}, opts)

    for allowed <- [admin, %{principal("a") | groups: ["ops"]}] do
      assert {:ok, report} = Policy.explain(allowed, "t1", principal("a"), %{"zone" => "b"}, opts)
      assert report.policy_version == 1
      assert report.reason == :direct_rule

      assert report.decisions == %{
               discover: :allow,
               ask: :allow,
               notify: :allow,
               route: {:deny, :default_deny}
             }
    end

    assert [
             %{action: :policy_reload},
             %{action: :explain, actor_id: "id-admin"},
             %{action: :explain, actor_id: "id-a"}
           ] = Audit.recent_events(audit)
  end

  test "concurrent copies of one version produce exactly one audited write", %{
    opts: opts,
    audit: audit
  } do
    results =
      1..16
      |> Task.async_stream(fn _ -> Policy.reload(policy(10), opts) end)
      |> Enum.frequencies()

    assert results == %{
             {:ok, {:ok, %{version: 10, warnings: []}}} => 1,
             {:ok, {:error, :stale_policy_version}} => 15
           }

    assert [%{action: :policy_reload, policy_version: 10}] = Audit.recent_events(audit)
  end

  test "the initial snapshot needs audit and explain reports expired credentials", %{
    args: args,
    audit: audit
  } do
    stop_supervised!(Policy)
    args = Keyword.put(args, :initial_policy, policy())
    Audit.set_sink_status(:down, audit)
    denied = start_supervised!({Policy, args})
    assert Policy.version(server: denied) == 0
    stop_supervised!(Policy)

    Audit.set_sink_status(:up, audit)
    server = start_supervised!({Policy, args})
    assert Policy.version(server: server) == 1
    expired = %{principal("a") | expires_at: DateTime.utc_now()}
    assert {:ok, report} = Policy.explain(principal("admin"), "t1", expired, "b", server: server)
    assert report.reason == :expired
    assert Enum.all?(report.decisions, fn {_, decision} -> decision == {:deny, :expired} end)
    assert [%{action: :policy_reload}, %{action: :explain}] = Audit.recent_events(audit)
  end
end
