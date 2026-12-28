defmodule Mesh.PolicyPropertyTest do
  @moduledoc """
  MESH-1 and MESH-3 for random tenants and rules. A reference reads the pushed
  policy directly, with one search for each question, and `Mesh.Policy` must
  agree. MESH_POLICY_FUZZ_SEEDS sets the number of seeds, and
  MESH_POLICY_FUZZ_SEED the first one.
  """
  use ExUnit.Case, async: true
  import Mesh.Fuzz
  alias Mesh.{Audit, Fuzz, Policy, PolicyStore, Principal, Topic}

  @env "MESH_POLICY_FUZZ"
  @seeds 200
  @table :mesh_policy_property_snapshot
  @capabilities [:discover, :notify, :ask, :route]
  @tenants ["t1", "t2", "t3"]
  # All tenants use the same names, so a mix of two tenants finds a rule.
  @zones ["admin", "client", "reviewer", "worker", "deploy", "qa"]
  @kinds ["repo", "path", "role", "service", "branch"]
  @groups ["ops", "dev", "readers"]

  setup do
    store = start_supervised!({PolicyStore, name: nil, table: @table})
    audit = start_supervised!({Audit, name: nil})
    server = start_supervised!({Policy, name: nil, store: store, table: @table, audit_server: audit})
    %{opts: [server: server, table: @table, audit_server: audit], store: store}
  end

  test "each decision equals the direct reading of the pushed policy", %{opts: opts, store: store} do
    outcomes = [
      {:authorize, :allow},
      {:authorize, {:deny, :default_deny}},
      {:authorize, {:deny, :expired}},
      {:authorize, {:deny, :cross_tenant}},
      {:sender, :visible},
      {:sender, :named},
      {:sender, :anonymous},
      {:join, :attested, true},
      {:join, :attested, false},
      {:join, :claimed, true},
      {:join, :claimed, false},
      {:admin, true},
      {:admin, false},
      {:explain, :direct_rule},
      {:explain, :default_deny},
      {:explain, :expired},
      {:explain, :forbidden},
      {:explain, :cross_tenant},
      :one_way,
      :not_transitive
    ]

    Fuzz.run(@env, @seeds, outcomes, &policy_case/0, fn context, items ->
      :ok = PolicyStore.clear(store)
      policy = policy(context, items)
      pushed = if context.json, do: policy |> Jason.encode!() |> Jason.decode!(), else: policy
      assert {:ok, report} = Policy.reload(pushed, opts)
      assert report == %{version: context.version, warnings: warnings(policy)}
      queries = Enum.filter(items, &(elem(&1, 0) not in [:rule, :settings]))
      Enum.map(queries, &query(&1, policy, opts)) ++ directions(policy, opts)
    end)
  end

  test "a push replaces the whole policy or changes nothing", %{opts: opts, store: store} do
    generate = fn -> {nil, some(10, &push/0)} end
    outcomes = [:ok, :stale_policy_version, :invalid_policy]

    Fuzz.run(@env, @seeds, outcomes, generate, fn _, items ->
      :ok = PolicyStore.clear(store)
      empty = %{version: 0, tenants: %{}}

      {_, seen} =
        Enum.reduce(items, {empty, []}, fn {kind, input, policy}, {current, seen} ->
          before = PolicyStore.get_snapshot(@table)

          {expected, current} =
            cond do
              kind != :valid -> {{:error, :invalid_policy}, current}
              policy.version <= current.version -> {{:error, :stale_policy_version}, current}
              true -> {{:ok, %{version: policy.version, warnings: warnings(policy)}}, policy}
            end

          assert Policy.reload(input, opts) == expected
          assert Policy.version(opts) == current.version

          if match?({:error, _}, expected),
            do: assert(PolicyStore.get_snapshot(@table) == before, "#{kind} changed the snapshot")

          for tenant <- @tenants, from <- @zones, to <- @zones do
            actor = %{tenant: tenant, zone: from, live: true, groups: [], topics: []}
            capability = Enum.at(@capabilities, :erlang.phash2({tenant, from, to}, 4))
            target = %{tenant_id: tenant, zone: to}

            assert Policy.authorize(principal(actor), target, capability, opts) ==
                     authorize(current, actor, {tenant, to}, capability)
          end

          {current, [elem(expected, if(elem(expected, 0) == :ok, do: 0, else: 1)) | seen]}
        end)

      seen
    end)
  end

  ## The reference

  defp rule(policy, tenant, from, to) do
    Enum.find(policy.tenants[tenant][:rules] || [], &(&1.from_zone == from and &1.to_zone == to))
  end

  defp granted?(policy, tenant, from, to, capability) do
    rule = rule(policy, tenant, from, to)
    rule != nil and capability in rule.capabilities
  end

  defp authorize(policy, from, {tenant, zone}, capability) do
    cond do
      from.tenant != tenant -> {:deny, :cross_tenant}
      not from.live -> {:deny, :expired}
      granted?(policy, tenant, from.zone, zone, capability) -> :allow
      true -> {:deny, :default_deny}
    end
  end

  defp sender(policy, from, to) do
    same? = from.tenant == to.tenant
    rule = same? && rule(policy, from.tenant, from.zone, to.zone)

    cond do
      same? and to.live and granted?(policy, to.tenant, to.zone, from.zone, :discover) ->
        {:visible, from.id}

      rule && rule[:hidden_sender_alias] ->
        {:alias, rule.hidden_sender_alias}

      true ->
        {:alias, "anonymous"}
    end
  end

  defp join?(policy, actor, {kind, key, source}) do
    tenant = policy.tenants[actor.tenant]
    zones = tenant[:topic_join_rules] || %{}

    cond do
      tenant == nil or not actor.live -> false
      source == :attested -> {kind, key} in actor.topics
      is_map_key(zones, actor.zone) -> kind in zones[actor.zone]
      true -> kind not in (tenant[:reserved_topic_kinds] || ["role", "service"])
    end
  end

  defp admin?(policy, actor, name) do
    tenant = policy.tenants[name]
    groups = tenant[:admin_groups] || []

    tenant != nil and actor.tenant == name and actor.live and
      (actor.zone in (tenant[:admin_zones] || []) or groups -- actor.groups != groups)
  end

  # A pair that a longer path connects, and no direct rule grants.
  defp warnings(policy) do
    for {name, tenant} <- policy.tenants,
        capability <- @capabilities,
        edges = edges(tenant.rules, capability),
        {from, to} <- closure(edges) -- edges,
        from != to do
      "#{name}: transitive #{capability} from #{from} to #{to} contradicts direct deny"
    end
    |> Enum.sort()
  end

  defp edges(rules, capability),
    do: for(r <- rules, capability in r.capabilities, do: {r.from_zone, r.to_zone})

  defp closure(edges) do
    longer = for {a, b} <- edges, {^b, c} <- edges, do: {a, c}
    next = Enum.uniq(edges ++ longer)
    if length(next) == length(edges), do: edges, else: closure(next)
  end

  ## Checks

  defp query({:authorize, from, target, capability}, policy, opts) do
    expected = authorize(policy, from, target, capability)
    {tenant, zone} = target
    target = %{tenant_id: tenant, zone: zone}
    assert Policy.authorize(principal(from), target, capability, opts) == expected
    {:authorize, expected}
  end

  defp query({:sender, from, to}, policy, opts) do
    expected = sender(policy, from, to)
    assert Policy.sender_identity(principal(from), principal(to), opts) == expected

    case expected do
      {:visible, _} -> {:sender, :visible}
      {:alias, "anonymous"} -> {:sender, :anonymous}
      {:alias, _} -> {:sender, :named}
    end
  end

  defp query({:join, actor, {kind, key, source} = topic}, policy, opts) do
    expected = join?(policy, actor, topic)
    topic = %Topic{kind: kind, key: key, source: source}
    assert Policy.can_join_topic?(principal(actor), topic, opts) == expected
    {:join, source, expected}
  end

  defp query({:admin, actor, tenant}, policy, opts) do
    expected = admin?(policy, actor, tenant)
    assert Policy.tenant_admin?(principal(actor), tenant, opts) == expected
    {:admin, expected}
  end

  defp query({:explain, admin, tenant, source, target}, policy, opts) do
    result = Policy.explain(principal(admin), tenant, subject(source), subject(target), opts)
    tenants = for {_, %{tenant: name}} <- [source, target], name != nil, do: name

    cond do
      not admin?(policy, admin, tenant) ->
        assert result == {:error, :forbidden}
        {:explain, :forbidden}

      Enum.any?(tenants, &(&1 != tenant)) ->
        assert result == {:error, :cross_tenant}
        {:explain, :cross_tenant}

      true ->
        {kind, %{zone: from}} = source
        {_, %{zone: to}} = target
        live? = kind != :principal or elem(source, 1).live
        caller = %{tenant: tenant, zone: from, live: live?, groups: [], topics: [], id: "caller"}
        decisions = Map.new(@capabilities, &{&1, authorize(policy, caller, {tenant, to}, &1)})

        reason =
          cond do
            not live? -> :expired
            rule(policy, tenant, from, to) -> :direct_rule
            true -> :default_deny
          end

        assert {:ok, report} = result

        assert report == %{
                 tenant_id: tenant,
                 policy_version: policy.version,
                 from_zone: from,
                 to_zone: to,
                 decisions: decisions,
                 reason: reason
               }

        for capability <- @capabilities do
          assert decisions[capability] ==
                   Policy.authorize(principal(caller), %{tenant_id: tenant, zone: to}, capability, opts)
        end

        {:explain, reason}
    end
  end

  # A grant has one direction, one step and one tenant.
  defp directions(policy, opts) do
    for {tenant, %{rules: rules}} <- policy.tenants,
        %{from_zone: a, to_zone: b} = rule <- rules,
        capability <- rule.capabilities do
      ask = fn from_tenant, from, to_tenant, to, live? ->
        actor = %{tenant: from_tenant, zone: from, live: live?, groups: [], topics: []}
        Policy.authorize(principal(actor), %{tenant_id: to_tenant, zone: to}, capability, opts)
      end

      assert ask.(tenant, a, tenant, b, true) == :allow
      assert ask.(tenant, a, tenant, b, false) == {:deny, :expired}

      for other <- @tenants, other != tenant, live? <- [true, false] do
        assert ask.(other, a, tenant, b, live?) == {:deny, :cross_tenant}
        assert ask.(tenant, a, other, b, live?) == {:deny, :cross_tenant}
      end

      one_way =
        if not granted?(policy, tenant, b, a, capability) do
          assert ask.(tenant, b, tenant, a, true) == {:deny, :default_deny}
          [:one_way]
        end

      steps =
        for %{from_zone: ^b, to_zone: c} = next <- rules,
            capability in next.capabilities,
            not granted?(policy, tenant, a, c, capability) do
          assert ask.(tenant, a, tenant, c, true) == {:deny, :default_deny}
          :not_transitive
        end

      (one_way || []) ++ steps
    end
    |> List.flatten()
  end

  defp principal(actor) do
    {:ok, principal} =
      Principal.from_verified(%{
        tenant_id: actor.tenant,
        actor_id: actor[:id] || "caller",
        zone: actor.zone,
        groups: actor.groups,
        attested_topics: for({kind, key} <- actor.topics, do: %{kind: kind, key: key}),
        expires_at: System.system_time(:second) + if(actor.live, do: 600, else: -1)
      })

    principal
  end

  defp subject({:zone, %{zone: zone}}), do: zone
  defp subject({:map, %{tenant: nil, zone: zone}}), do: %{"zone" => zone}
  defp subject({:map, %{tenant: tenant, zone: zone}}), do: %{tenant_id: tenant, zone: zone}
  defp subject({:principal, actor}), do: principal(actor)

  ## Generators

  defp policy_case do
    names = Enum.take_random(@tenants, Enum.random(2..3))
    zones = Enum.take_random(@zones, Enum.random(4..6))
    rules = for tenant <- names, item <- rules(tenant, zones), do: item
    settings = for tenant <- names, do: {:settings, tenant, settings(zones)}
    queries = for _ <- 1..60, do: question(names, zones)
    context = %{version: :rand.uniform(9), tenants: names, json: one_in(2)}
    {context, rules ++ settings ++ queries}
  end

  defp rules(tenant, zones) do
    pairs = for from <- zones, to <- zones, from != to or one_in(4), do: {from, to}

    for {from, to} <- Enum.take_random(pairs, Enum.random(3..12)) do
      hidden = Enum.random([nil, nil, "guest", "#{tenant}-#{from}"])
      {:rule, tenant, from, to, hidden, subset(@capabilities)}
    end
  end

  defp settings(zones) do
    all = %{
      admin_zones: Enum.take_random(zones, 1),
      admin_groups: Enum.take_random(@groups, 1),
      reserved_topic_kinds: subset(@kinds),
      topic_join_rules: Map.new(Enum.take_random(zones, 2), &{&1, subset(@kinds)})
    }

    # An absent field takes its default.
    Map.take(all, Enum.reject(Map.keys(all), fn _ -> one_in(4) end))
  end

  defp question(names, zones) do
    new = fn -> actor(names, zones) end
    subject = fn -> {Enum.random([:zone, :map, :principal]), new.()} |> scope() end

    case :rand.uniform(8) do
      n when n <= 3 ->
        from = new.()
        to = near(from, new.())
        {:authorize, from, {to.tenant, to.zone}, Enum.random(@capabilities)}

      n when n <= 5 ->
        from = new.()
        {:sender, from, near(from, new.())}

      6 ->
        actor = new.()
        {kind, key} = if actor.topics != [] and one_in(2), do: hd(actor.topics), else: topic()
        {:join, actor, {kind, key, Enum.random([:attested, :claimed])}}

      7 ->
        actor = new.()
        {:admin, actor, near(actor, new.()).tenant}

      8 ->
        admin = %{new.() | groups: @groups, live: not one_in(8)}
        {_, source} = pair = subject.()
        pair = if one_in(3), do: pair, else: put_elem(pair, 1, near(admin, source) |> scoped(pair))
        {_, target} = other = subject.()
        other = if one_in(6), do: other, else: put_elem(other, 1, near(admin, target) |> scoped(other))
        {:explain, admin, near(admin, new.()).tenant, pair, other}
    end
  end

  # Most questions stay in one tenant.
  defp near(actor, other), do: if(one_in(5), do: other, else: %{other | tenant: actor.tenant})

  # A zone name has no tenant of its own, and a map can omit it.
  defp scope({:zone, actor}), do: {:zone, %{actor | tenant: nil}}
  defp scope({:map, actor}), do: {:map, if(one_in(2), do: %{actor | tenant: nil}, else: actor)}
  defp scope(subject), do: subject

  defp scoped(actor, {_, %{tenant: nil}}), do: %{actor | tenant: nil}
  defp scoped(actor, _), do: actor

  defp actor(names, zones) do
    zone = Enum.random(zones ++ ["nowhere"])

    %{
      tenant: if(one_in(12), do: "ghost", else: Enum.random(names)),
      zone: zone,
      id: "id-#{zone}",
      live: not one_in(5),
      groups: subset(@groups),
      topics: Enum.uniq(some(2, &topic/0))
    }
  end

  defp topic, do: {Enum.random(@kinds), Enum.random(["one", "two"])}

  defp policy(context, items) do
    tenants =
      Map.new(context.tenants, fn tenant ->
        rules =
          for {:rule, ^tenant, from, to, hidden, capabilities} <- items do
            rule = %{from_zone: from, to_zone: to, capabilities: capabilities}
            if hidden, do: Map.put(rule, :hidden_sender_alias, hidden), else: rule
          end

        settings = for {:settings, ^tenant, settings} <- items, reduce: %{}, do: (_ -> settings)
        {tenant, Map.put(settings, :rules, rules)}
      end)

    %{version: context.version, tenants: tenants}
  end

  # {kind, input, policy}: the input is the policy itself or one broken copy.
  defp push do
    names = Enum.take_random(@tenants, Enum.random(2..3))
    zones = Enum.take_random(@zones, 4)
    items = for tenant <- names, item <- rules(tenant, zones), do: item
    items = items ++ for tenant <- names, do: {:settings, tenant, settings(zones)}
    policy = policy(%{version: :rand.uniform(12), tenants: names}, items)

    case Enum.random([:valid, :document, :tenant, :rule]) do
      :valid ->
        input = if one_in(2), do: policy |> Jason.encode!() |> Jason.decode!(), else: policy
        {:valid, input, policy}

      :document ->
        {kind, input} = Enum.random(broken_documents(policy))
        {kind, input, policy}

      :tenant ->
        name = Enum.random(names)
        {kind, tenant} = Enum.random(broken_tenants(policy.tenants[name]))
        {kind, put_in(policy.tenants[name], tenant), policy}

      :rule ->
        name = Enum.random(names)
        rules = policy.tenants[name].rules
        i = :rand.uniform(length(rules)) - 1
        {kind, broken} = Enum.random(broken_rules(Enum.at(rules, i)))
        rules = if kind == :same_edge, do: [broken | rules], else: List.replace_at(rules, i, broken)
        {kind, put_in(policy.tenants[name].rules, Enum.shuffle(rules)), policy}
    end
  end

  defp broken_documents(policy) do
    [name | _] = Map.keys(policy.tenants)
    versions = for version <- [0, -1, nil, "7", 1.5], do: {:version, %{policy | version: version}}

    versions ++
      [
        no_version: Map.delete(policy, :version),
        no_tenants: Map.delete(policy, :tenants),
        tenant_list: %{policy | tenants: []},
        unknown_field: Map.put(policy, :tenant, %{}),
        two_versions: Map.put(policy, "version", 99),
        two_tenants: put_in(policy.tenants[String.to_atom(name)], policy.tenants[name]),
        blank_tenant: put_in(policy.tenants[" "], policy.tenants[name]),
        no_document: nil
      ]
  end

  defp broken_tenants(tenant) do
    [
      no_tenant: nil,
      no_rules: Map.delete(tenant, :rules),
      rule_map: %{tenant | rules: %{}},
      unknown_field: Map.put(tenant, :admin_zone, ["admin"]),
      two_fields: Map.put(tenant, "rules", []),
      zone_text: Map.put(tenant, :admin_zones, "admin"),
      blank_group: Map.put(tenant, :admin_groups, ["ops", ""]),
      kind_number: Map.put(tenant, :reserved_topic_kinds, [1]),
      join_list: Map.put(tenant, :topic_join_rules, ["admin"]),
      join_text: Map.put(tenant, :topic_join_rules, %{"admin" => "repo"})
    ]
  end

  defp broken_rules(rule) do
    [
      same_edge: %{rule | capabilities: @capabilities},
      no_rule: nil,
      no_from: Map.delete(rule, :from_zone),
      no_to: Map.delete(rule, :to_zone),
      no_capabilities: Map.delete(rule, :capabilities),
      blank_zone: %{rule | to_zone: " "},
      bad_text: %{rule | from_zone: <<255>>},
      capability_text: %{rule | capabilities: "ask"},
      unknown_capability: %{rule | capabilities: [:ask, :root]},
      blank_alias: Map.put(rule, :hidden_sender_alias, " "),
      number_alias: Map.put(rule, :hidden_sender_alias, 1),
      unknown_field: Map.put(rule, :capability, :ask)
    ]
  end
end
