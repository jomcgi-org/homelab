defmodule Mesh.Policy do
  @moduledoc """
  Serializes policy reloads. Authorization reads one immutable snapshot and
  evaluates only the requested direction. Indirect grants never grant access.
  """
  use GenServer

  alias Mesh.{Audit, PolicyStore, Principal, Topic}

  @capabilities [:discover, :notify, :ask, :route]
  @reserved ["role", "service"]
  @empty %{version: 0, tenants: %{}}

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  @spec reload(map(), keyword()) ::
          {:ok, %{version: pos_integer(), warnings: [String.t()]}} | {:error, atom()}
  def reload(policy, opts \\ []) do
    server = opts[:server] || opts[:policy] || __MODULE__
    GenServer.call(server, {:reload, policy})
  end

  @spec version(keyword()) :: non_neg_integer()
  def version(opts \\ []), do: snapshot(opts).version

  @doc "The direct edges of the current policy that a request to a sandbox needs."
  @spec edges(keyword()) :: %{version: non_neg_integer(), tenants: map()}
  def edges(opts \\ []) do
    policy = snapshot(opts)

    tenants =
      Map.new(policy.tenants, fn {tenant, %{rules: rules}} ->
        edges =
          for {{from, to}, rule} <- rules,
              capabilities = Enum.filter([:discover, :route], &(&1 in rule.capabilities)),
              capabilities != [],
              do: [from, to, capabilities]

        {tenant, %{edges: edges}}
      end)

    %{version: policy.version, tenants: tenants}
  end

  @spec authorize(Principal.t(), %{tenant_id: String.t(), zone: String.t()}, atom(), keyword()) ::
          :allow | {:deny, atom()}
  def authorize(%Principal{} = from, %{tenant_id: tenant, zone: zone}, capability, opts \\ []) do
    cond do
      tenant != from.tenant_id -> {:deny, :cross_tenant}
      Principal.expired?(from) -> {:deny, :expired}
      true -> decide(snapshot(opts), tenant, from.zone, zone, capability)
    end
  end

  @spec can_join_topic?(Principal.t(), Topic.t(), keyword()) :: boolean()
  def can_join_topic?(%Principal{} = principal, %Topic{} = topic, opts \\ []) do
    not Principal.expired?(principal) and topic_allowed?(principal, topic, opts)
  end

  # Existing claims can outlive the JWT. Only can_join_topic? admits new claims.
  def topic_allowed?(principal, topic, opts) do
    policy = snapshot(opts).tenants[principal.tenant_id]

    cond do
      is_nil(policy) ->
        false

      topic.source == :attested ->
        topic in principal.attested_topics

      topic.source != :claimed ->
        false

      true ->
        case Map.fetch(policy.topic_join_rules, principal.zone) do
          {:ok, kinds} -> topic.kind in kinds
          :error -> topic.kind not in policy.reserved_topic_kinds
        end
    end
  end

  @doc "Whether the current policy makes this principal an admin of the tenant."
  @spec tenant_admin?(Principal.t(), String.t(), keyword()) :: boolean()
  def tenant_admin?(%Principal{} = principal, tenant, opts \\ []),
    do: admin?(principal, tenant, snapshot(opts).tenants[tenant])

  @spec sender_identity(Principal.t(), Principal.t(), keyword()) ::
          {:visible | :alias, String.t()}
  def sender_identity(%Principal{} = from, %Principal{} = to, opts \\ []) do
    policy = snapshot(opts)

    cond do
      from.tenant_id != to.tenant_id ->
        {:alias, "anonymous"}

      (opts[:parked_recipient] == true or not Principal.expired?(to)) and
          decide(policy, to.tenant_id, to.zone, from.zone, :discover) == :allow ->
        {:visible, from.actor_id}

      true ->
        rule = edge(policy, from.tenant_id, from.zone, to.zone)
        {:alias, rule[:hidden_sender_alias] || "anonymous"}
    end
  end

  @spec explain(Principal.t(), String.t(), String.t() | map(), String.t() | map(), keyword()) ::
          {:ok, map()} | {:error, atom()}
  def explain(%Principal{} = admin, tenant_id, source, target, opts \\ []) do
    policy = snapshot(opts)

    with true <- admin?(admin, tenant_id, policy.tenants[tenant_id]),
         {:ok, from} <- zone(source, tenant_id),
         {:ok, to} <- zone(target, tenant_id),
         :ok <-
           Audit.record(
             :explain,
             %{tenant_id: tenant_id, actor_id: admin.actor_id, policy_version: policy.version},
             server: audit_server(opts)
           ) do
      reason =
        cond do
          is_struct(source, Principal) and Principal.expired?(source) -> :expired
          edge(policy, tenant_id, from, to) -> :direct_rule
          true -> :default_deny
        end

      decisions =
        Map.new(@capabilities, fn capability ->
          result =
            if reason == :expired,
              do: {:deny, :expired},
              else: decide(policy, tenant_id, from, to, capability)

          {capability, result}
        end)

      {:ok,
       %{
         tenant_id: tenant_id,
         policy_version: policy.version,
         from_zone: from,
         to_zone: to,
         decisions: decisions,
         reason: reason
       }}
    else
      false -> {:error, :forbidden}
      error -> error
    end
  end

  @impl true
  def init(opts) do
    store = Keyword.get(opts, :store, PolicyStore)
    table = Keyword.get(opts, :table, store)

    state = %{
      store: store,
      table: table,
      audit_server: Keyword.get(opts, :audit_server, Audit),
      metrics_table: opts[:metrics_table]
    }

    if opts[:initial_policy] && PolicyStore.get_snapshot(table) == :empty do
      apply_policy(opts[:initial_policy], state)
    end

    {:ok, state}
  end

  @impl true
  def handle_call({:reload, input}, _from, state), do: {:reply, apply_policy(input, state), state}
  def handle_call(:context, _from, state), do: {:reply, state, state}

  defp apply_policy(input, state) do
    reply =
      with {:ok, policy} <- parse(input),
           true <- policy.version > version(table: state.table),
           warnings = warnings(policy),
           :ok <-
             Audit.record(:policy_reload, %{policy_version: policy.version},
               server: state.audit_server,
               metrics_table: state.metrics_table
             ),
           :ok <- PolicyStore.put_snapshot(state.store, policy) do
        {:ok, %{version: policy.version, warnings: warnings}}
      else
        false -> {:error, :stale_policy_version}
        error -> error
      end

    result =
      case reply do
        {:ok, _} -> :ok
        {:error, reason} -> reason
      end

    :telemetry.execute([:mesh, :policy, :reload], %{count: 1}, %{
      result: result,
      metrics_table: state.metrics_table
    })

    reply
  end

  defp snapshot(opts) do
    table = opts[:table] || opts[:store] || context(opts, :table, :mesh_policy_store)

    case PolicyStore.get_snapshot(table) do
      {:ok, policy} -> policy
      :empty -> @empty
    end
  end

  defp audit_server(opts), do: opts[:audit_server] || context(opts, :audit_server, Audit)

  defp context(opts, key, default) do
    server = opts[:server] || opts[:policy]
    if server, do: GenServer.call(server, :context)[key], else: default
  end

  defp decide(snapshot, tenant, from, to, capability) do
    rule = edge(snapshot, tenant, from, to)
    if rule && capability in rule.capabilities, do: :allow, else: {:deny, :default_deny}
  end

  defp edge(policy, tenant, from, to), do: get_in(policy.tenants, [tenant, :rules, {from, to}])

  defp admin?(_, _, nil), do: false

  defp admin?(admin, tenant, policy) do
    admin.tenant_id == tenant and not Principal.expired?(admin) and
      (admin.zone in policy.admin_zones or Enum.any?(admin.groups, &(&1 in policy.admin_groups)))
  end

  defp zone(zone, _) when is_binary(zone) and zone != "", do: {:ok, zone}

  defp zone(spec, tenant) when is_map(spec) do
    if Map.get(spec, :tenant_id, Map.get(spec, "tenant_id", tenant)) == tenant do
      zone(Map.get(spec, :zone, Map.get(spec, "zone")), tenant)
    else
      {:error, :cross_tenant}
    end
  end

  defp zone(_, _), do: {:error, :invalid_target}

  # Parse the whole document before any audit or write. Unknown fields and
  # ambiguous keys reject the push, including misspelled restrictions.
  defp parse(input) do
    fields = fields!(input, [:version, :tenants])

    require_valid(
      is_integer(fields[:version]) and fields.version > 0 and is_map(fields[:tenants])
    )

    tenants = named_map!(fields.tenants, &tenant!/1)
    {:ok, %{version: fields.version, tenants: tenants}}
  catch
    :invalid_policy -> {:error, :invalid_policy}
  end

  defp tenant!(input) do
    tenant =
      fields!(input, [
        :rules,
        :reserved_topic_kinds,
        :topic_join_rules,
        :admin_zones,
        :admin_groups
      ])

    require_valid(is_list(tenant[:rules]))

    rules =
      Enum.reduce(tenant.rules, %{}, fn input, rules ->
        rule = fields!(input, [:from_zone, :to_zone, :capabilities, :hidden_sender_alias])
        edge = {string!(rule[:from_zone]), string!(rule[:to_zone])}
        require_valid(not Map.has_key?(rules, edge) and is_list(rule[:capabilities]))
        hidden = rule[:hidden_sender_alias]
        if not is_nil(hidden), do: string!(hidden)
        capabilities = Enum.map(rule.capabilities, &enum!(&1, @capabilities))
        Map.put(rules, edge, %{capabilities: capabilities, hidden_sender_alias: hidden})
      end)

    %{
      rules: rules,
      reserved_topic_kinds: strings!(Map.get(tenant, :reserved_topic_kinds, @reserved)),
      topic_join_rules: named_map!(Map.get(tenant, :topic_join_rules, %{}), &strings!/1),
      admin_zones: strings!(Map.get(tenant, :admin_zones, [])),
      admin_groups: strings!(Map.get(tenant, :admin_groups, []))
    }
  end

  defp fields!(input, keys), do: map!(input, &enum!(&1, keys), &Function.identity/1)
  defp named_map!(input, parse), do: map!(input, &name!/1, parse)

  defp map!(input, key_fn, value_fn) do
    require_valid(is_map(input) and not is_struct(input))

    Enum.reduce(input, %{}, fn {key, value}, acc ->
      key = key_fn.(key)
      require_valid(not Map.has_key?(acc, key))
      Map.put(acc, key, value_fn.(value))
    end)
  end

  defp enum!(value, keys) do
    Enum.find(keys, &(value == &1 or value == Atom.to_string(&1))) || throw(:invalid_policy)
  end

  defp name!(key) when is_atom(key) and not is_nil(key) and not is_boolean(key),
    do: Atom.to_string(key)

  defp name!(key), do: string!(key)

  defp strings!(values) do
    require_valid(is_list(values))
    Enum.map(values, &string!/1)
  end

  defp string!(value) do
    require_valid(is_binary(value) and String.valid?(value) and String.trim(value) != "")
    value
  end

  defp require_valid(true), do: :ok
  defp require_valid(false), do: throw(:invalid_policy)

  defp warnings(policy) do
    for {tenant, %{rules: rules}} <- policy.tenants,
        capability <- @capabilities,
        {from, to} <- contradictions(rules, capability) do
      "#{tenant}: transitive #{capability} from #{from} to #{to} contradicts direct deny"
    end
    |> Enum.sort()
  end

  defp contradictions(rules, capability) do
    graph = :digraph.new([:private])

    try do
      for {{from, to}, rule} <- rules, capability in rule.capabilities do
        :digraph.add_vertex(graph, from)
        :digraph.add_vertex(graph, to)
        :digraph.add_edge(graph, from, to)
      end

      for from <- :digraph.vertices(graph),
          to <- :digraph_utils.reachable_neighbours([from], graph),
          from != to,
          to not in :digraph.out_neighbours(graph, from),
          do: {from, to}
    after
      :digraph.delete(graph)
    end
  end
end
