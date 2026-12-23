defmodule Mesh.RateLease do
  @moduledoc """
  Coordinator for renewable request and wake quotas. Nodes renew by reporting
  demand. Rebalancing or renewing a lease never resets usage in the current
  one-second window. Finite spend goes through Mesh.Meter.Broker.

  A coordinator needs a strict majority of its observed cluster. Set
  :expected_cluster_size to enforce a minimum size before discovery.
  """
  use GenServer

  @group :mesh_rate_lease_coordinators
  @renewable [:req_per_sec, :wake_per_sec, "req_per_sec", "wake_per_sec"]
  @finite ~w(customer_credits execution_budget provider_cash_exposure)a ++
            ~w(customer_credits execution_budget provider_cash_exposure)

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  def configure_quota(key, rate, opts \\ []) do
    cond do
      key in @finite or Keyword.get(opts, :unit_kind, :req_per_sec) not in @renewable ->
        {:error, :finite_spend_forbidden}

      not (is_number(rate) and rate > 0) ->
        {:error, :invalid_rate}

      true ->
        call(opts, {:configure, key, rate, opts[:mode]})
    end
  end

  def acquire_lease(key, node_id, demand \\ 1, opts \\ []) do
    call(opts, {:acquire, key, node_id, demand})
  end

  def consume(key, node_id, amount \\ 1, opts \\ []) do
    call(opts, {:consume, key, node_id, amount})
  end

  def expire_leases(opts \\ []), do: call(opts, :expire)

  defp call(opts, msg) do
    local = opts[:rate_lease] || opts[:server] || __MODULE__
    request(local, local, msg, 4)
  end

  # Redirect in the caller. Coordinators never block on one another when
  # membership changes while two requests are in flight.
  defp request(local, target, msg, hops) do
    case GenServer.call(target, msg) do
      {:redirect, pid} when hops > 0 -> request(local, pid, msg, hops - 1)
      {:redirect, _} -> {:error, :unavailable}
      result -> result
    end
  catch
    :exit, _ when target != local and hops > 0 ->
      Process.sleep(10)
      request(local, local, msg, hops - 1)

    :exit, _ ->
      {:error, :unavailable}
  end

  @impl true
  def init(opts) do
    scope = opts[:pg] || if(Process.whereis(:mesh_pg), do: :mesh_pg, else: :pg)
    mode = opts[:mode] || :even_share

    expected_size =
      Keyword.get_lazy(opts, :expected_cluster_size, fn ->
        case :application.get_env(:kernel, :sync_nodes_optional) do
          {:ok, peers} when is_list(peers) and peers != [] ->
            length(Enum.uniq([node() | peers]))

          _ ->
            1
        end
      end)

    state = %{
      pg: if(Process.whereis(scope), do: scope),
      pg_ref: nil,
      seen_peers: %{},
      expected_cluster_size: expected_size,
      ttl: opts[:ttl_ms] || 20_000,
      refresh: opts[:refresh_ms] || 5_000,
      mode: mode,
      clock: opts[:clock] || fn -> System.monotonic_time(:millisecond) end,
      metrics_table: opts[:metrics_table],
      quotas: %{}
    }

    initial_quotas = opts[:initial_quotas] || []

    with :ok <- validate_initial_quotas(initial_quotas),
         true <-
           state.mode in [:even_share, :demand_weighted] and is_integer(state.ttl) and
             state.ttl > 0 and is_integer(state.refresh) and state.refresh > 0 and
             is_integer(state.expected_cluster_size) and state.expected_cluster_size > 0 do
      # Merge surviving peer definitions first (keeping dynamically registered
      # keys), then apply local configured quotas so rolling config updates take
      # precedence over obsolete peer rates while preserving live usage counters.
      state =
        if state.pg do
          {ref, peers} = :pg.monitor(state.pg, @group)
          peer_defs = fetch_peer_quotas(peers)
          state = merge_peer_quotas(state, peer_defs)
          state = apply_initial_quotas(state, initial_quotas, mode)
          :ok = :pg.join(state.pg, @group, self())
          state = observe(%{state | pg_ref: ref}, [self() | peers])

          if length([self() | peers]) * 2 > state.expected_cluster_size do
            for {key, rate} <- initial_quotas do
              if Map.get(peer_defs, key) != %{rate: rate, mode: mode} do
                broadcast_quota(state.pg, key, rate, mode)
              end
            end
          end

          state
        else
          apply_initial_quotas(state, initial_quotas, mode)
        end

      Process.send_after(self(), :expire, state.refresh)
      {:ok, state}
    else
      {:error, reason} -> {:stop, reason}
      false -> {:stop, :invalid_lease_options}
    end
  end

  defp validate_initial_quotas(quotas) when is_list(quotas) do
    Enum.reduce_while(quotas, :ok, fn
      {key, _rate}, :ok when key in @finite ->
        {:halt, {:error, :finite_spend_forbidden}}

      {_key, rate}, :ok when is_number(rate) and rate > 0 ->
        {:cont, :ok}

      _, :ok ->
        {:halt, {:error, :invalid_lease_options}}
    end)
  end

  defp validate_initial_quotas(_), do: {:error, :invalid_lease_options}

  defp apply_initial_quotas(state, quotas, mode) do
    Enum.reduce(quotas, state, fn {key, rate}, acc ->
      put_quota(acc, key, rate, mode)
    end)
  end

  @impl true
  def handle_cast({:sync_quota, key, rate, mode}, state) do
    {:noreply, put_quota(state, key, rate, mode)}
  end

  @impl true
  def handle_call(:snapshot_quotas, _, state) do
    defs = Map.new(state.quotas, fn {k, q} -> {k, %{rate: q.rate, mode: q.mode}} end)
    {:reply, defs, state}
  end

  def handle_call(msg, _, state) do
    members = members(state.pg)
    state = observe(state, members)

    if length(members) * 2 > state.expected_cluster_size do
      case Enum.min_by(members, &{node(&1), &1}) do
        pid when pid == self() -> process_request(msg, state)
        pid -> {:reply, {:redirect, pid}, state}
      end
    else
      reason = if match?({:consume, _, _, _}, msg), do: :lease_expired, else: :quorum_lost
      emit_decision({:error, reason}, state.metrics_table)
      {:reply, {:error, reason}, state}
    end
  end

  defp members(nil), do: [self()]
  defp members(scope), do: :pg.get_members(scope, @group) |> Enum.uniq()

  # Keep each node's peak simultaneous coordinator count. A replacement
  # PID after a rolling restart occupies the same slot as its predecessor.
  defp observe(state, members) do
    counts = Enum.frequencies_by(members, &node/1)
    seen = Map.merge(state.seen_peers, counts, fn _, old, new -> max(old, new) end)
    expected = max(state.expected_cluster_size, Enum.sum(Map.values(seen)))
    %{state | seen_peers: seen, expected_cluster_size: expected}
  end

  defp process_request({:configure, key, rate, mode}, state) do
    if mode in [nil, :even_share, :demand_weighted] do
      resolved_mode = mode || state.mode
      state = put_quota(state, key, rate, resolved_mode)
      broadcast_quota(state.pg, key, rate, resolved_mode)
      {:reply, :ok, state}
    else
      {:reply, {:error, :invalid_mode}, state}
    end
  end

  defp put_quota(state, key, rate, mode) do
    # Replica startup can repeat configuration within a live window.
    previous = state.quotas[key] || %{nodes: %{}, window: nil, used: 0}
    quota = Map.merge(previous, %{rate: rate, mode: mode})
    put_in(state.quotas[key], quota)
  end

  defp broadcast_quota(nil, _, _, _), do: :ok

  defp broadcast_quota(scope, key, rate, mode) do
    for pid <- :pg.get_members(scope, @group), pid != self() do
      GenServer.cast(pid, {:sync_quota, key, rate, mode})
    end

    :ok
  end

  defp fetch_peer_quotas(peers) do
    Enum.reduce(peers, %{}, fn
      pid, acc when pid != self() ->
        try do
          Map.merge(acc, GenServer.call(pid, :snapshot_quotas, 500))
        catch
          :exit, _ -> acc
        end

      _, acc ->
        acc
    end)
  end

  defp merge_peer_quotas(state, defs) do
    Enum.reduce(defs, state, fn {key, %{rate: rate, mode: mode}}, acc ->
      put_quota(acc, key, rate, mode)
    end)
  end

  defp process_request(:expire, state), do: {:reply, :ok, sweep(state)}

  defp process_request({op, key, id, value}, state) do
    case state.quotas[key] do
      nil ->
        reason = if op == :consume, do: :lease_expired, else: :unknown_quota
        emit_decision({:error, reason}, state.metrics_table)
        {:reply, {:error, reason}, state}

      quota ->
        now = state.clock.()
        nodes = active(quota.nodes, now)
        window = Integer.floor_div(now, 1_000)
        used = if quota.window == window, do: quota.used, else: 0
        quota = %{quota | used: used, window: window}
        {result, nodes} = update(op, quota, nodes, id, value, now, state.ttl)
        used = if op == :consume and result == :ok, do: used + value, else: used
        emit_decision(result, state.metrics_table)
        {:reply, result, put_in(state.quotas[key], %{quota | nodes: nodes, used: used})}
    end
  end

  defp emit_decision(result, metrics_table) do
    outcome =
      case result do
        :ok -> :allow
        {:ok, _} -> :ok
        {:error, reason} -> reason
      end

    :telemetry.execute([:mesh, :rate_lease, :decision], %{count: 1}, %{
      result: outcome,
      metrics_table: metrics_table
    })
  end

  @impl true
  def handle_info({ref, :join, @group, peers}, %{pg_ref: ref} = state) do
    # Record joins even on idle followers, before a partition can isolate them.
    {:noreply, observe(observe(state, peers), members(state.pg))}
  end

  def handle_info({ref, :leave, @group, _}, %{pg_ref: ref} = state), do: {:noreply, state}

  def handle_info(:expire, state) do
    Process.send_after(self(), :expire, state.refresh)
    {:noreply, sweep(state)}
  end

  defp sweep(state) do
    now = state.clock.()
    quotas = Map.new(state.quotas, fn {k, q} -> {k, %{q | nodes: active(q.nodes, now)}} end)
    %{state | quotas: quotas}
  end

  defp active(nodes, now), do: Map.reject(nodes, fn {_, n} -> n.expires_at_ms <= now end)

  defp update(:acquire, q, nodes, id, demand, now, ttl) when is_number(demand) and demand > 0 do
    node = Map.get(nodes, id, %{used: 0, window: Integer.floor_div(now, 1000)})
    node = Map.merge(node, %{demand: demand, expires_at_ms: now + ttl})
    nodes = Map.put(nodes, id, node)
    lease = %{grant: grant(q, nodes, node), ttl_ms: ttl, expires_at_ms: now + ttl}
    {{:ok, lease}, nodes}
  end

  defp update(:acquire, _, nodes, _, _, _, _), do: {{:error, :invalid_demand}, nodes}

  defp update(:consume, q, nodes, id, amount, now, _) do
    case nodes[id] do
      nil ->
        {{:error, :lease_expired}, nodes}

      node ->
        window = Integer.floor_div(now, 1000)
        used = if node.window == window, do: node.used, else: 0

        if is_number(amount) and amount > 0 and q.used + amount <= q.rate and
             used + amount <= grant(q, nodes, node) do
          {:ok, Map.put(nodes, id, %{node | used: used + amount, window: window})}
        else
          {{:error, :rate_limited}, nodes}
        end
    end
  end

  defp grant(%{mode: :even_share, rate: rate}, nodes, _), do: rate / map_size(nodes)

  defp grant(%{mode: :demand_weighted, rate: rate}, nodes, node) do
    rate * node.demand / Enum.sum_by(nodes, fn {_, n} -> n.demand end)
  end
end
