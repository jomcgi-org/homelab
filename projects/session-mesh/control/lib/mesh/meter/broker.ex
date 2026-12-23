defmodule Mesh.Meter.Broker do
  @moduledoc """
  One stable holder of prepaid ledger reservations. The server serializes
  admission and settlement. The caller runs the upstream operation so a slow
  call cannot block drain. Only trusted broker code may supply verified claims.

  A larger watermark step amortizes ledger round trips. Any outage allowance
  is prepaid inside that watermark. An outage never creates new credit.
  """
  use GenServer
  alias Mesh.Metrics
  alias Mesh.Meter.{ChargeToken, Outbox}

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  def execute_call(spec, upstream_fun, opts \\ []) do
    server = opts[:broker] || opts[:meter_broker] || opts[:server] || __MODULE__

    case GenServer.call(server, {:admit, spec}, :infinity) do
      {:dispatch, broker, attempt} ->
        result = run_upstream(upstream_fun, spec)
        GenServer.call(broker, {:complete, attempt, result}, :infinity)

      reply ->
        reply
    end
  end

  def drain(server \\ __MODULE__), do: GenServer.call(server, :drain, :infinity)
  def flush_all(server \\ __MODULE__), do: GenServer.call(server, :flush, :infinity)
  def recover_outbox(server \\ __MODULE__), do: GenServer.call(server, :recover, :infinity)

  @impl true
  def init(opts) do
    Process.flag(:trap_exit, true)
    adapter = opts[:adapter] || Mesh.Meter.GRPC
    rpc = opts[:adapter_opts] || Keyword.take(opts, [:endpoint, :channel])

    state = %{
      holder: Keyword.fetch!(opts, :holder_id),
      adapter: adapter,
      rpc: rpc,
      metrics: Keyword.take(opts, [:metrics_table]),
      owns_channel: adapter == Mesh.Meter.GRPC and is_nil(rpc[:channel]),
      outbox: [server: opts[:outbox] || Outbox],
      token_opts: Keyword.take(opts, [:keys_server, :invalidated_jtis]),
      duration: opts[:max_call_duration_ms] || 5_000,
      ttl: opts[:ttl_seconds] || 30,
      target: opts[:bucket_target_units] || 1_000,
      step: opts[:watermark_step_units] || 1,
      fallback: opts[:outage_fallback_units] || 0,
      draining: false,
      current: %{},
      buckets: %{},
      cache: %{}
    }

    if is_binary(state.holder) and state.holder != "" and
         Enum.all?([state.target, state.step, state.ttl], &(is_integer(&1) and &1 > 0)) and
         Enum.all?([state.duration, state.fallback], &(is_integer(&1) and &1 >= 0)) do
      Process.send_after(self(), :sweep, 5_000)
      {:ok, connect(state)}
    else
      {:stop, :invalid_broker_options}
    end
  end

  defp connect(%{owns_channel: true} = state) do
    case Mesh.Meter.GRPC.connect(state.rpc) do
      {:ok, channel} -> %{state | rpc: Keyword.put(state.rpc, :channel, channel)}
      _ -> %{state | rpc: Keyword.delete(state.rpc, :channel)}
    end
  end

  defp connect(state), do: state

  @impl true
  def handle_info(:sweep, state) do
    now = System.system_time(:second)
    cache = Map.reject(state.cache, fn {_, v} -> Map.has_key?(v, :result) and v.exp <= now end)
    state = if state.owns_channel and is_nil(state.rpc[:channel]), do: connect(state), else: state
    {_, state} = sweep(%{state | cache: cache})
    Process.send_after(self(), :sweep, 5_000)
    {:noreply, state}
  end

  def handle_info({:DOWN, ref, :process, _, _}, state) do
    # A caller may die after dispatch. Keep its amount held and release any
    # concurrent retries without starting another upstream operation.
    case Enum.find(state.cache, fn {_, entry} -> entry[:monitor] == ref end) do
      nil -> {:noreply, state}
      {key, _} -> {:noreply, complete_cache(state, key, {:error, :upstream_failed})}
    end
  end

  def handle_info({:EXIT, pid, _}, state) do
    case state.rpc[:channel] do
      %{adapter_payload: %{conn_pid: ^pid}} -> {:noreply, connect(state)}
      _ -> {:noreply, state}
    end
  end

  @impl true
  def terminate(reason, state) do
    if reason in [:normal, :shutdown] and not state.draining, do: close_all(state)
    if state.owns_channel and state.rpc[:channel], do: GRPC.Stub.disconnect(state.rpc[:channel])
    :ok
  end

  @impl true
  def handle_call({:admit, _}, _, %{draining: true} = state),
    do: {:reply, {:error, :draining}, state}

  def handle_call({:admit, spec}, {caller, _} = from, state) do
    key = cache_key(spec)
    hash = spec[:request_hash]

    case state.cache[key] do
      nil when not is_nil(key) and not is_binary(hash) ->
        {:reply, {:error, :invalid_request_hash}, state}

      nil ->
        admit(state, spec, key, caller)

      %{hash: ^hash, result: result} ->
        {:reply, result, state}

      %{hash: ^hash, waiters: waiters} ->
        {:noreply, put_in(state.cache[key].waiters, [from | waiters])}

      _ ->
        {:reply, {:error, :conflict}, state}
    end
  end

  def handle_call({:complete, attempt, result}, _, state) do
    {reply, state} = finish(state, attempt, result)
    {:reply, reply, complete_cache(state, attempt.cache_key, reply)}
  end

  def handle_call(:drain, _, state) do
    {count, state} = close_all(%{state | draining: true})

    unresolved =
      for %{status: :in_flight} = a <- Outbox.pending_attempts(state.outbox), do: a.attempt_id

    {:reply, {:ok, %{settled_reservations: count, unresolved_attempts: unresolved}}, state}
  end

  def handle_call(:flush, _, state) do
    {_, state} = close_all(state)

    {:reply, if(map_size(state.buckets) == 0, do: :ok, else: {:error, :ledger_unavailable}),
     state}
  end

  def handle_call(:recover, _, state) do
    {totals, state} = sweep(state)
    {:reply, {:ok, totals}, state}
  end

  defp cache_key(%{idempotency_key: key} = spec) when not is_nil(key) do
    # Scope the response to the same credential, even on a cache hit.
    scope = {spec[:charge_token] || spec[:claims], spec[:unit_kind] || "customer_credits", key}
    :crypto.hash(:sha256, :erlang.term_to_binary(scope))
  end

  defp cache_key(_), do: nil

  defp complete_cache(state, nil, _), do: state

  defp complete_cache(state, key, result) do
    %{hash: hash, waiters: waiters, exp: exp, monitor: monitor} = state.cache[key]
    Process.demonitor(monitor, [:flush])
    Enum.each(waiters, &GenServer.reply(&1, result))
    put_in(state.cache[key], %{hash: hash, result: result, exp: exp})
  end

  defp admit(state, spec, key, caller) do
    unit = spec[:unit_kind] || "customer_credits"
    units = spec[:estimated_units]

    with {:ok, claims} <- credentials(spec, state.token_opts),
         {:ok, cap} <- limit(claims, unit, units),
         :ok <- check_ceiling(spec),
         {:ok, bucket, state} <- reserve(state, spec, claims, unit, cap),
         {:ok, bucket} <- authorize(state, bucket, units) do
      id = random_id()

      attempt = %{
        attempt_id: id,
        reservation_id: bucket.reservation_id,
        fencing_epoch: bucket.fencing_epoch,
        authorized_through_units: bucket.authorized_through_units,
        settle_seq: bucket.settle_seq,
        jti: claims.jti,
        subjects: claims.subjects,
        unit_kind: unit,
        worst_case_units: units,
        request_hash: spec[:request_hash],
        session_id: claims.session_id,
        trace_id: claims.trace_id,
        actor_uid: claims.actor_uid,
        activation_id: claims.activation_id,
        model: spec.cost_basis.model,
        workload_asserted: claims.workload_asserted,
        cache_key: key
      }

      :ok = Outbox.record_attempt(attempt, state.outbox)
      bucket = %{bucket | allocated: bucket.allocated + units, open: MapSet.put(bucket.open, id)}
      state = put_in(state.buckets[bucket.reservation_id], bucket)

      state =
        if key,
          do:
            put_in(state.cache[key], %{
              hash: attempt.request_hash,
              waiters: [],
              exp: claims.exp,
              monitor: Process.monitor(caller)
            }),
          else: state

      {:reply, {:dispatch, self(), attempt}, state}
    else
      {:error, reason, state} -> {:reply, {:error, reason}, state}
      {:error, reason} -> {:reply, {:error, reason}, state}
    end
  end

  defp credentials(%{charge_token: token}, opts), do: ChargeToken.verify(token, opts)
  defp credentials(spec, opts), do: ChargeToken.validate(spec[:claims], opts)

  defp limit(claims, unit, units) do
    case Enum.find(claims.limits, &(&1.unit_kind == unit)) do
      %{max_units: cap} when is_integer(units) and units > 0 and units <= cap -> {:ok, cap}
      _ -> {:error, :insufficient_funds}
    end
  end

  defp check_ceiling(
         %{cost_basis: %{model: model, input_tokens_est: input, max_output_tokens: output}} = spec
       )
       when is_binary(model) and model != "" and is_integer(input) and input >= 0 and
              is_integer(output) and output >= 0 do
    ceiling = Map.get(spec, :max_token_ceiling, input + output)

    if is_integer(ceiling) and input + output <= ceiling,
      do: :ok,
      else: {:error, :token_ceiling_exceeded}
  end

  defp check_ceiling(_), do: {:error, :invalid_cost_basis}

  defp reserve(state, spec, claims, unit, cap) do
    key = {claims.subjects, unit, claims.jti}
    current = state.buckets[state.current[key]]

    cond do
      current && (current.cap != cap or current.request_hash != spec[:request_hash]) ->
        {:error, :conflict}

      current && current.allocated + spec.estimated_units <= current.granted_units &&
        current.cost_basis == spec.cost_basis && fresh(current, state) == :ok ->
        {:ok, current, state}

      true ->
        state = retire(state, current)

        params = %{
          request_id: random_id(),
          holder_id: state.holder,
          subjects: claims.subjects,
          jti: claims.jti,
          jti_cap: cap,
          unit_kind: unit,
          cost_basis: spec.cost_basis,
          min_units: spec.estimated_units,
          requested_units: min(cap, max(state.target, spec.estimated_units)),
          request_hash: spec[:request_hash],
          ttl_seconds: state.ttl
        }

        case rpc(state, :reserve, params, spec[:charge_token]) do
          {:ok, grant} when grant.granted_units >= spec.estimated_units ->
            bucket = %{
              key: key,
              # Keep the verified credential with its grant, never in the outbox or channel.
              charge_token: spec[:charge_token],
              cap: cap,
              request_hash: params.request_hash,
              cost_basis: params.cost_basis,
              reservation_id: grant.reservation_id,
              fencing_epoch: grant.fencing_epoch,
              granted_units: grant.granted_units,
              expires_at_ms: expiry(grant),
              authorized_through_units: 0,
              spent_units: 0,
              settle_seq: 0,
              allocated: 0,
              open: MapSet.new(),
              pending: []
            }

            state = put_in(state.current[key], grant.reservation_id)
            state = put_in(state.buckets[grant.reservation_id], bucket)
            {:ok, bucket, state}

          {:ok, _} ->
            {:error, :insufficient_funds, state}

          {:error, reason} ->
            {:error, reason, state}
        end
    end
  end

  defp retire(state, nil), do: state

  defp retire(state, bucket) do
    state = %{state | current: Map.delete(state.current, bucket.key)}
    if MapSet.size(bucket.open) == 0, do: close(state, bucket), else: state
  end

  defp fresh(bucket, state) do
    if System.system_time(:millisecond) + state.duration < bucket.expires_at_ms,
      do: :ok,
      else: {:error, :lease_expired}
  end

  defp expiry(%{expires_at_ms: ms}) when is_integer(ms), do: ms

  defp expiry(%{expires_at: %{seconds: s} = timestamp}),
    do: s * 1000 + div(Map.get(timestamp, :nanos, 0), 1_000_000)

  defp expiry(%{expires_at: %DateTime{} = dt}), do: DateTime.to_unix(dt, :millisecond)
  defp expiry(_), do: 0

  defp authorize(state, bucket, units) do
    required = bucket.allocated + units

    cond do
      fresh(bucket, state) != :ok ->
        {:error, :lease_expired, retire(state, bucket)}

      required <= bucket.authorized_through_units ->
        {:ok, bucket}

      true ->
        target = max(required + state.fallback, bucket.authorized_through_units + state.step)
        watermark = min(bucket.granted_units, target)

        case settle(state, bucket, watermark, false) do
          {:ok, updated} ->
            if fresh(updated, state) == :ok,
              do: {:ok, updated},
              else: {:error, :lease_expired, retire(state, updated)}

          {:error, :fenced} ->
            {:error, :fenced, forget(state, bucket)}

          {:error, reason} ->
            {:error, reason, state}
        end
    end
  end

  defp run_upstream(fun, spec) do
    case fun.() do
      {:error, _} = error -> error
      {:ok, response, units, usage} -> {:ok, response, units, usage}
      {:ok, response, units} when is_integer(units) -> {:ok, response, units, %{}}
      {:ok, response, usage} when is_map(usage) -> measured(spec, response, usage)
      {:ok, response} -> measured(spec, response, response)
      response -> measured(spec, response, response)
    end
  rescue
    _ -> {:error, :upstream_failed}
  catch
    _, _ -> {:error, :upstream_failed}
  end

  defp measured(spec, response, details) do
    usage = if is_map(details), do: details, else: %{}

    units =
      if fun = spec[:actual_units_fn],
        do: fun.(response),
        else: Map.get(usage, :actual_units, spec.estimated_units)

    {:ok, response, units, usage}
  end

  defp finish(state, attempt, {:ok, response, units, usage})
       when is_integer(units) and units >= 0 and units <= attempt.worst_case_units and
              is_map(usage) do
    raw_tokens = Map.get(usage, :tokens, usage)

    tokens =
      Map.take(if(is_map(raw_tokens), do: raw_tokens, else: %{}), [
        :input_tokens,
        :output_tokens,
        :cached_tokens,
        :reasoning_tokens
      ])

    event =
      attempt
      |> Map.take([:attempt_id, :subjects, :session_id, :trace_id, :actor_uid, :activation_id])
      |> Map.merge(%{usage_event_id: random_id(), tokens: Map.put(tokens, :model, attempt.model)})

    :ok = Outbox.complete_attempt(attempt.attempt_id, units, event, state.outbox)

    # Settlement retries carry cumulative totals. Count each completed attempt once.
    Metrics.inc(
      :session_mesh_meter_units_spent_total,
      %{unit_kind: attempt.unit_kind},
      units,
      state.metrics
    )

    receipt = %{
      response: response,
      charged_units: units,
      attempt_id: attempt.attempt_id,
      usage_event_id: event.usage_event_id
    }

    state =
      case state.buckets[attempt.reservation_id] do
        nil ->
          # Drain already finalized the reservation with this attempt held.
          recover(state)
          state

        bucket ->
          bucket = %{
            bucket
            | spent_units: bucket.spent_units + units,
              pending: [event | bucket.pending],
              open: MapSet.delete(bucket.open, attempt.attempt_id)
          }

          state = put_in(state.buckets[bucket.reservation_id], bucket)

          cond do
            MapSet.size(bucket.open) == 0 and
                (bucket.allocated == bucket.granted_units or
                   state.current[bucket.key] != bucket.reservation_id) ->
              close(state, bucket)

            state.step == 1 or bucket.allocated == bucket.authorized_through_units ->
              case settle(state, bucket, bucket.authorized_through_units, false) do
                {:ok, updated} -> put_in(state.buckets[bucket.reservation_id], updated)
                {:error, :fenced} -> forget(state, bucket)
                {:error, _} -> state
              end

            true ->
              state
          end
      end

    {{:ok, receipt}, state}
  end

  # An unknown outcome must stay held. No provider usage can be inferred from
  # an exception, a lost response or an invalid measurement.
  defp finish(state, _, {:error, reason}) when is_atom(reason), do: {{:error, reason}, state}
  defp finish(state, _, _), do: {{:error, :invalid_usage}, state}

  defp close_all(state) do
    count = map_size(state.buckets)
    state = Enum.reduce(Map.values(state.buckets), state, &close(&2, &1))
    {count - map_size(state.buckets), state}
  end

  defp close(state, bucket) do
    case settle(state, bucket, bucket.authorized_through_units, true) do
      {:ok, _} -> forget(state, bucket)
      {:error, :fenced} -> forget(state, bucket)
      {:error, _} -> state
    end
  end

  defp forget(state, bucket) do
    current =
      if state.current[bucket.key] == bucket.reservation_id,
        do: Map.delete(state.current, bucket.key),
        else: state.current

    %{state | current: current, buckets: Map.delete(state.buckets, bucket.reservation_id)}
  end

  defp settle(state, bucket, watermark, final) do
    request = %{
      reservation_id: bucket.reservation_id,
      fencing_epoch: bucket.fencing_epoch,
      settle_seq: bucket.settle_seq + 1,
      spent_units: bucket.spent_units,
      authorized_through_units: watermark,
      final: final,
      usage_events: Enum.reverse(bucket.pending),
      unresolved_attempt_ids: if(final, do: MapSet.to_list(bucket.open), else: [])
    }

    case rpc(state, :settle, request, bucket.charge_token) do
      {:ok, ack}
      when ack.settle_seq == request.settle_seq and
             ack.authorized_through_units == watermark and ack.final == final ->
        acknowledge(state, bucket.pending)

        {:ok,
         %{
           bucket
           | settle_seq: ack.settle_seq,
             authorized_through_units: watermark,
             expires_at_ms: expiry(ack),
             pending: []
         }}

      {:ok, _} ->
        {:error, :invalid_ack}

      {:error, :fenced} ->
        acknowledge(state, bucket.pending)
        {:error, :fenced}

      {:error, _} = error ->
        error
    end
  end

  defp acknowledge(_, []), do: :ok

  defp acknowledge(state, events) do
    :ok = Outbox.mark_settled(Enum.map(events, & &1.attempt_id), state.outbox)
  end

  # Batch tails and transient failures must settle even if traffic stops.
  defp sweep(state) do
    totals = recover(state)

    Enum.reduce(state.buckets, {totals, state}, fn
      {_, %{pending: []}}, acc ->
        acc

      {id, bucket}, {totals, state} ->
        n = length(bucket.pending)

        case settle(state, bucket, bucket.authorized_through_units, false) do
          {:ok, updated} ->
            {%{totals | recovered: totals.recovered + n}, put_in(state.buckets[id], updated)}

          {:error, :fenced} ->
            {%{recovered: totals.recovered + n, late_debits: totals.late_debits + n},
             forget(state, bucket)}

          {:error, _} ->
            {totals, state}
        end
    end)
  end

  # Replay all counters for the reservation, including earlier acknowledged
  # charges. Only pending events need retransmission. Keep unknown calls held.
  defp recover(state) do
    Outbox.all_attempts(state.outbox)
    |> Enum.group_by(&{&1.reservation_id, &1.fencing_epoch})
    |> Enum.reduce(%{recovered: 0, late_debits: 0}, fn {{id, epoch}, attempts}, totals ->
      pending = for a <- attempts, a.status == :finished, do: a.usage_event
      open = for a <- attempts, a.status == :in_flight, do: a.attempt_id

      if Map.has_key?(state.buckets, id) or (pending == [] and open == []) do
        totals
      else
        last_seq = attempts |> Enum.map(&Map.get(&1, :settle_seq, 0)) |> Enum.max()
        watermark = attempts |> Enum.map(&Map.get(&1, :authorized_through_units, 0)) |> Enum.max()

        request = %{
          reservation_id: id,
          fencing_epoch: epoch,
          settle_seq: last_seq + length(attempts) + 1,
          spent_units: Enum.sum_by(attempts, & &1.actual_units),
          authorized_through_units: max(watermark, Enum.sum_by(attempts, & &1.worst_case_units)),
          usage_events: pending,
          unresolved_attempt_ids: open,
          final: true
        }

        case rpc(state, :settle, request) do
          {:ok, %{final: true, settle_seq: seq}} when seq == request.settle_seq ->
            acknowledge(state, pending)
            %{totals | recovered: totals.recovered + length(pending)}

          {:error, :fenced} ->
            # MeterService records pre-dispatch events before reporting a stale epoch.
            acknowledge(state, pending)

            %{
              recovered: totals.recovered + length(pending),
              late_debits: totals.late_debits + length(pending)
            }

          _ ->
            totals
        end
      end
    end)
  end

  defp rpc(state, method, params, token \\ nil) do
    opts = if token, do: Keyword.put(state.rpc, :charge_token, token), else: state.rpc
    reply = invoke(state.adapter, method, params, opts)

    result =
      case reply do
        {:ok, _} -> :ok
        {:error, reason} -> reason
      end

    case method do
      :reserve ->
        labels = %{unit_kind: params.unit_kind, result: result}
        Metrics.inc(:session_mesh_meter_reserve_total, labels, 1, state.metrics)

      :settle ->
        Metrics.inc(:session_mesh_meter_settle_total, %{result: result}, 1, state.metrics)
    end

    reply
  end

  defp invoke(adapter, method, params, opts) do
    case apply(adapter, method, [params, opts]) do
      {:error, reason} when reason in [:unavailable, :timeout] -> {:error, :ledger_unavailable}
      other -> other
    end
  catch
    :exit, _ -> {:error, :ledger_unavailable}
  end

  defp random_id, do: Base.url_encode64(:crypto.strong_rand_bytes(16), padding: false)
end
