defmodule Mesh.RateLease do
  @moduledoc """
  Coordinator for renewable request and wake quotas. Nodes renew by reporting
  demand. Rebalancing or renewing a lease never resets usage in the current
  one-second window. Finite spend goes through Mesh.Meter.Broker.
  """
  use GenServer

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

  defp call(opts, msg), do: GenServer.call(opts[:rate_lease] || opts[:server] || __MODULE__, msg)

  @impl true
  def init(opts) do
    state = %{
      ttl: opts[:ttl_ms] || 20_000,
      refresh: opts[:refresh_ms] || 5_000,
      mode: opts[:mode] || :even_share,
      clock: opts[:clock] || fn -> System.monotonic_time(:millisecond) end,
      metrics_table: opts[:metrics_table],
      quotas: %{}
    }

    if state.mode in [:even_share, :demand_weighted] and is_integer(state.ttl) and
         state.ttl > 0 and is_integer(state.refresh) and state.refresh > 0 do
      Process.send_after(self(), :expire, state.refresh)
      {:ok, state}
    else
      {:stop, :invalid_lease_options}
    end
  end

  @impl true
  def handle_call({:configure, key, rate, mode}, _, state) do
    if mode in [nil, :even_share, :demand_weighted] do
      quota = %{rate: rate, mode: mode || state.mode, nodes: %{}}
      {:reply, :ok, put_in(state.quotas[key], quota)}
    else
      {:reply, {:error, :invalid_mode}, state}
    end
  end

  def handle_call(:expire, _, state), do: {:reply, :ok, sweep(state)}

  def handle_call({op, key, id, value}, _, state) do
    case state.quotas[key] do
      nil ->
        reason = if op == :consume, do: :lease_expired, else: :unknown_quota
        emit_decision({:error, reason}, state.metrics_table)
        {:reply, {:error, reason}, state}

      quota ->
        now = state.clock.()
        nodes = active(quota.nodes, now)
        {result, nodes} = update(op, quota, nodes, id, value, now, state.ttl)
        emit_decision(result, state.metrics_table)
        {:reply, result, put_in(state.quotas[key].nodes, nodes)}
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

        if is_number(amount) and amount > 0 and used + amount <= grant(q, nodes, node) do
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
