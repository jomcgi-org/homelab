defmodule Mesh.Meter.Bucket do
  @moduledoc """
  The worker of one bucket key. It alone talks to the ledger about the
  reservations of that key, so each reservation has one strict sequence of
  settlements. A slow ledger call holds up only this key.

  The broker sends each job and gets one :done message for it. A worker that
  dies takes only its counters with it. The journal still has each attempt, and
  recovery closes those reservations.
  """
  use GenServer
  alias Mesh.Metrics
  alias Mesh.Meter.{Charge, Ledger, Outbox, Recovery}

  # Backoff between two tries to give an unused reservation back.
  @release_ms 5_000
  @release_max_ms 300_000

  def start_link(config), do: GenServer.start_link(__MODULE__, {self(), config})

  def run(pid, ref, job, rpc), do: GenServer.cast(pid, {:run, ref, job, rpc})

  @impl true
  def init({broker, config}) do
    state = %{broker: broker, rpc: [], current: nil, buckets: %{}, releases: []}
    {:ok, Map.merge(config, state)}
  end

  @impl true
  def handle_cast({:run, ref, job, rpc}, state) do
    {result, state} = perform(job, %{state | rpc: rpc})
    live? = state.buckets != %{} or state.releases != []
    send(state.broker, {:done, self(), ref, result, live?})
    {:noreply, state}
  end

  def handle_cast(:stop, state), do: {:stop, :normal, state}

  defp perform({:admit, call}, state) do
    id = Ledger.random_id()

    with {:ok, bucket, state} <- reserve(state, call),
         {:ok, bucket} <- authorize(state, bucket, call.spec.estimated_units, id) do
      :ok = Outbox.record_attempt(attempt(call, bucket, id), state.outbox)
      {{:ok, attempt(call, bucket, id)}, allocate(state, bucket, call)}
    else
      {:error, reason, state} -> {{:error, reason}, state}
      {:error, reason} -> {{:error, reason}, state}
    end
  end

  # An attempt of another service. Its own claim gives it a bucket of its own.
  defp perform({:admit_attempt, %{id: id} = call}, state) do
    case Outbox.fetch_attempt(id, state.outbox) do
      nil -> admit_attempt(state, call)
      # The reply was lost in a restart. The ledger still holds the estimate.
      %{status: :in_flight, request_hash: hash} when hash == call.spec.request_hash -> {:ok, state}
      _ -> {{:error, :conflict}, state}
    end
  end

  defp perform({:complete, attempt, result}, state), do: finish(state, attempt, result)

  defp perform({:settle, id, tenant, outcome}, state) do
    case Outbox.fetch_attempt(id, state.outbox) do
      %{tenant_id: ^tenant, status: :in_flight} = attempt -> settle_attempt(state, attempt, outcome)
      %{tenant_id: ^tenant} = attempt -> {replay(attempt, outcome), state}
      _ -> {{:error, :not_found}, state}
    end
  end

  defp perform({:charge, id}, state) do
    case Outbox.fetch_charge(id, state.outbox) do
      nil -> {:ok, state}
      charge -> {Charge.run(state, charge), state}
    end
  end

  # Batch tails and transient failures must settle even if traffic stops.
  defp perform(:sweep, state) do
    state = release_all(state)
    now = System.system_time(:second)

    {totals, state} =
      Enum.reduce(state.buckets, {Recovery.zero(), state}, fn
        {_, %{attempt_exp: exp, open: open} = bucket}, {totals, state}
        when is_integer(exp) and map_size(open) > 0 ->
          cond do
            # The caller is gone. The ledger keeps the estimate as uncertain.
            exp + Recovery.grace_s() < now ->
              flush_bucket(state, abandon(bucket), :close, totals)

            bucket.retry ->
              flush_bucket(state, bucket, :close, totals)

            true ->
              {totals, state}
          end

        {_, %{pending: [], retry: nil, open: open}}, acc when map_size(open) > 0 ->
          acc

        {_, bucket}, {totals, state} ->
          flush_bucket(state, bucket, :sweep, totals)
      end)

    {totals, state}
  end

  defp perform(:close, state) do
    count = map_size(state.buckets)
    state = Enum.reduce(Map.values(state.buckets), state, &close(&2, &1))
    left = map_size(state.buckets)
    # The process can end after this job, and the journal has no unanswered
    # admission. So give them back now.
    state = Enum.reduce(state.releases, %{state | releases: []}, &release(&2, &1))
    {%{closed: count - left, left: left + length(state.releases)}, state}
  end

  defp attempt(%{claims: claims, spec: spec} = call, bucket, id) do
    %{
      attempt_id: id,
      reservation_id: bucket.reservation_id,
      fencing_epoch: bucket.fencing_epoch,
      authorized_through_units: bucket.authorized_through_units,
      settle_seq: bucket.settle_seq,
      jti: claims.jti,
      subjects: claims.subjects,
      unit_kind: call.unit,
      worst_case_units: spec.estimated_units,
      request_hash: spec[:request_hash],
      session_id: claims.session_id,
      trace_id: claims.trace_id,
      actor_uid: claims.actor_uid,
      activation_id: claims.activation_id,
      model: spec.cost_basis.model,
      workload_asserted: claims.workload_asserted,
      cache_key: call[:cache_key]
    }
  end

  defp allocate(state, bucket, call) do
    bucket = %{bucket | allocated: bucket.allocated + call.spec.estimated_units}
    put_in(state.buckets[bucket.reservation_id], bucket)
  end

  defp reserve(state, %{spec: spec, cap: cap} = call) do
    current = state.buckets[state.current]

    cond do
      current && (current.cap != cap or current.request_hash != spec[:request_hash]) ->
        {:error, :conflict}

      current && current.retry ->
        {:error, :ledger_unavailable}

      current && current.allocated + spec.estimated_units <= current.granted_units &&
        current.cost_basis == spec.cost_basis && fresh(current, state) == :ok ->
        {:ok, current, state}

      true ->
        state = retire(state, current)
        params = reservation(state, call, max(state.target, spec.estimated_units), state.ttl)

        case Ledger.rpc(state, :reserve, params, spec[:charge_token]) do
          {:ok, grant} when grant.granted_units >= spec.estimated_units ->
            {bucket, state} = open(state, call, grant)
            {:ok, bucket, %{state | current: grant.reservation_id}}

          {:ok, _} ->
            {:error, :insufficient_funds, state}

          {:error, reason} ->
            {:error, reason, state}
        end
    end
  end

  defp reservation(state, %{claims: claims, spec: spec, cap: cap} = call, target, ttl) do
    %{
      request_id: Ledger.random_id(),
      holder_id: state.holder,
      subjects: claims.subjects,
      jti: claims.jti,
      jti_cap: cap,
      unit_kind: call.unit,
      cost_basis: spec.cost_basis,
      min_units: spec.estimated_units,
      requested_units: min(cap, target),
      request_hash: spec[:request_hash],
      bucket_pct: state.bucket_pct,
      ttl_seconds: ttl
    }
  end

  # Own the reservation before the journal names it, so recovery stays away.
  defp open(state, %{spec: spec, cap: cap}, grant) do
    :ets.insert(state.live, {grant.reservation_id, self()})

    bucket = %{
      # Keep the verified credential with its grant, never in the outbox or channel.
      charge_token: spec[:charge_token],
      cap: cap,
      request_hash: spec[:request_hash],
      cost_basis: spec.cost_basis,
      reservation_id: grant.reservation_id,
      fencing_epoch: grant.fencing_epoch,
      granted_units: grant.granted_units,
      expires_at_ms: Ledger.expiry(grant),
      authorized_through_units: 0,
      spent_units: 0,
      settle_seq: 0,
      allocated: 0,
      open: %{},
      retry: nil,
      pending: [],
      # The token end of an attempt of another service, and nil in a shared bucket.
      attempt_exp: nil,
      abandoned: []
    }

    {bucket, put_in(state.buckets[grant.reservation_id], bucket)}
  end

  defp retire(state, nil), do: state

  defp retire(state, bucket) do
    state = %{state | current: nil}
    if map_size(bucket.open) == 0, do: close(state, bucket), else: state
  end

  defp fresh(bucket, state) do
    if System.system_time(:millisecond) + state.duration < bucket.expires_at_ms,
      do: :ok,
      else: {:error, :lease_expired}
  end

  defp authorize(state, bucket, units, id) do
    required = bucket.allocated + units

    if fresh(bucket, state) != :ok do
      {:error, :lease_expired, retire(state, bucket)}
    else
      watermark =
        if required <= bucket.authorized_through_units do
          bucket.authorized_through_units
        else
          target = max(required + state.fallback, bucket.authorized_through_units + state.step)
          min(bucket.granted_units, target)
        end

      candidate = %{bucket | open: Map.put(bucket.open, id, units)}

      case settle(state, candidate, settlement(candidate, watermark, false)) do
        {:ok, updated} ->
          if fresh(updated, state) == :ok,
            do: {:ok, updated},
            else: {:error, :lease_expired, retire(state, %{updated | open: bucket.open})}

        {:error, :fenced} ->
          {:error, :fenced, forget(state, bucket)}

        {:error, reason} ->
          {:error, reason, state}
      end
    end
  end

  defp admit_attempt(state, %{spec: spec, claims: claims, id: id} = call) do
    units = spec.estimated_units
    params = reservation(state, call, units, spec.ttl_seconds)
    release = %{params: params, token: spec.charge_token, grant: nil, attempt: nil}

    case Ledger.rpc(state, :reserve, params, spec.charge_token) do
      {:ok, grant} when grant.granted_units >= units ->
        {bucket, state} = open(state, call, grant)
        candidate = %{bucket | open: %{id => units}, attempt_exp: claims.exp}
        attempt = Map.merge(attempt(call, candidate, id), service_fields(call))
        register(state, call, candidate, attempt, %{release | grant: grant})

      {:ok, grant} ->
        {{:error, :insufficient_funds}, release(state, %{release | grant: grant})}

      {:error, :ledger_unavailable} = error ->
        # The ledger can hold the estimate without telling.
        {error, release_later(state, release)}

      {:error, _} = error ->
        {error, state}
    end
  end

  defp register(state, call, bucket, attempt, release) do
    request = settlement(bucket, bucket.granted_units, false)

    case settle(state, bucket, request) do
      {:ok, bucket} ->
        counters = Map.take(bucket, [:authorized_through_units, :settle_seq])

        case Outbox.record_attempt(Map.merge(attempt, counters), state.outbox) do
          :ok -> {:ok, allocate(state, bucket, call)}
          error -> {error, release(drop(state, bucket), %{release | attempt: {attempt, request}})}
        end

      {:error, :ledger_unavailable} = error ->
        {error, release_later(drop(state, bucket), %{release | attempt: {attempt, request}})}

      {:error, reason} when reason in [:fenced, :not_found] ->
        {{:error, reason}, drop(state, bucket)}

      error ->
        {error, release(drop(state, bucket), release)}
    end
  end

  defp service_fields(%{claims: claims, spec: spec}) do
    fields = Map.take(claims, [:tenant_id, :request_id, :exp])
    Map.put(fields, :credential_source, spec.cost_basis[:credential_source])
  end

  defp drop(state, bucket) do
    :ets.delete(state.live, bucket.reservation_id)
    %{state | buckets: Map.delete(state.buckets, bucket.reservation_id)}
  end

  # A reservation without a dispatch must not wait for the end of its lease,
  # because it holds money and a concurrency slot. An unanswered step is
  # repeated with the same content first, which tells what the ledger holds.
  defp release(state, release) do
    if give_back(state, release), do: state, else: release_later(state, release)
  end

  defp release_later(state, release) do
    now = System.monotonic_time(:millisecond)
    ends = Map.get(release, :ends, now + release.params.ttl_seconds * 1000)
    delay = min(Map.get(release, :delay, div(@release_ms, 2)) * 2, @release_max_ms)
    release = Map.merge(release, %{ends: ends, delay: delay, due: now + delay})
    # The ledger itself gives an unregistered reservation back with its lease. It
    # keeps a registered attempt, so only an answer ends that release.
    if release.attempt != nil or release.due < ends,
      do: update_in(state.releases, &[release | &1]),
      else: state
  end

  defp release_all(%{releases: []} = state), do: state

  defp release_all(state) do
    now = System.monotonic_time(:millisecond)
    {due, waiting} = Enum.split_with(state.releases, &(&1.due <= now))
    Enum.reduce(due, %{state | releases: waiting}, &release(&2, &1))
  end

  defp give_back(state, %{grant: nil} = release) do
    case Ledger.rpc(state, :reserve, release.params, release.token) do
      {:ok, grant} -> give_back(state, %{release | grant: grant})
      # A refusal means that the first request holds nothing.
      {:error, reason} -> reason != :ledger_unavailable
    end
  end

  defp give_back(state, %{grant: grant, attempt: nil} = release) do
    request = %{
      reservation_id: grant.reservation_id,
      fencing_epoch: grant.fencing_epoch,
      settle_seq: 1,
      spent_units: 0,
      authorized_through_units: 0,
      final: true,
      usage_events: [],
      unresolved_attempt_ids: [],
      unresolved_worst_case_units: %{}
    }

    answered?(Ledger.rpc(state, :settle, request, release.token))
  end

  defp give_back(state, %{attempt: {attempt, registration}} = release) do
    case Ledger.rpc(state, :settle, registration, release.token) do
      answer when elem(answer, 0) == :ok or answer == {:error, :fenced} ->
        # The ledger releases a registered attempt only with its usage, also
        # after the end of its lease.
        final = %{
          registration
          | settle_seq: 2,
            final: true,
            usage_events: [event(attempt, %{})],
            unresolved_attempt_ids: [],
            unresolved_worst_case_units: %{}
        }

        answered?(Ledger.rpc(state, :settle, final, release.token))

      {:error, reason} when reason in [:ledger_unavailable, :not_found] ->
        reason != :ledger_unavailable

      {:error, _} ->
        give_back(state, %{release | attempt: nil})
    end
  end

  defp answered?({:error, :ledger_unavailable}), do: false
  defp answered?(_), do: true

  defp finish(state, attempt, {:ok, response, units, usage})
       when is_integer(units) and units >= 0 and units <= attempt.worst_case_units and
              is_map(usage) do
    raw_tokens = Map.get(usage, :tokens, usage)
    tokens = if(is_map(raw_tokens), do: raw_tokens, else: %{})
    event = event(attempt, tokens)
    :ok = Outbox.complete_attempt(attempt.attempt_id, units, event, state.outbox)

    receipt = %{
      response: response,
      charged_units: units,
      attempt_id: attempt.attempt_id,
      usage_event_id: event.usage_event_id
    }

    {{:ok, receipt}, spend(state, attempt, units, event)}
  end

  # An unknown outcome must stay held. No provider usage can be inferred from
  # an exception, a lost response or an invalid measurement.
  defp finish(state, _, {:error, reason}) when is_atom(reason), do: {{:error, reason}, state}
  defp finish(state, _, _), do: {{:error, :invalid_usage}, state}

  # The caller reports that nobody can tell the cost. The ledger keeps the
  # estimate as uncertain and frees the concurrency slot.
  defp settle_attempt(state, attempt, %{units: :uncertain} = outcome) do
    state =
      case state.buckets[attempt.reservation_id] do
        nil ->
          key = {attempt.reservation_id, attempt.fencing_epoch}

          # An open reservation keeps its journal entry for the next recovery.
          with {:closed, _} <- Recovery.one(state, key, self()),
               do: abandon_attempts(state, attempt, [attempt.attempt_id])

          state

        bucket ->
          close(state, abandon(bucket))
      end

    {{:settled, receipt(attempt, outcome), nil}, state}
  end

  defp settle_attempt(state, attempt, %{units: units, tokens: tokens} = outcome) do
    spent = min(units, attempt.worst_case_units)
    event = event(attempt, tokens)

    charge =
      if units > spent do
        # The estimate was too low, but the provider has done the work.
        charge = Charge.new(attempt, units - spent)

        :ok =
          Outbox.complete_attempt_with_charge(
            attempt.attempt_id,
            spent,
            event,
            charge,
            state.outbox
          )

        labels = %{unit_kind: attempt.unit_kind}
        Metrics.inc(:session_mesh_meter_overage_units_total, labels, units - spent, state.metrics)
        charge.charge_id
      else
        :ok = Outbox.complete_attempt(attempt.attempt_id, spent, event, state.outbox)
        nil
      end

    state = spend(state, attempt, spent, event)
    {{:settled, receipt(attempt, outcome), charge}, state}
  end

  # The first settlement of an attempt stands. A retry after a lost reply gets
  # the same receipt, and another cost is an error of the caller.
  defp replay(attempt, outcome) do
    receipt = receipt(attempt, outcome)

    same? =
      if is_nil(attempt.usage_event),
        do: receipt.status == :uncertain,
        else:
          receipt.status == :settled and receipt.charged_units == attempt.actual_units and
            receipt.overage_units == Map.get(attempt, :overage_units, 0)

    if same?, do: {:settled, receipt, nil}, else: {:error, :conflict}
  end

  defp receipt(attempt, %{units: :uncertain}) do
    %{
      attempt_id: attempt.attempt_id,
      status: :uncertain,
      charged_units: attempt.worst_case_units,
      overage_units: 0
    }
  end

  defp receipt(attempt, %{units: units}) do
    %{
      attempt_id: attempt.attempt_id,
      status: :settled,
      charged_units: min(units, attempt.worst_case_units),
      overage_units: max(units - attempt.worst_case_units, 0)
    }
  end

  defp event(attempt, tokens) do
    tokens = Map.take(tokens, [:input_tokens, :output_tokens, :cached_tokens, :reasoning_tokens])

    attempt
    |> Map.take([:attempt_id, :subjects, :session_id, :trace_id, :actor_uid, :activation_id])
    |> Map.merge(%{
      usage_event_id: Ledger.random_id(),
      tokens: Map.put(tokens, :model, attempt.model)
    })
  end

  defp spend(state, attempt, units, event) do
    # Settlement retries carry cumulative totals. Count each completed attempt once.
    Metrics.inc(
      :session_mesh_meter_units_spent_total,
      %{unit_kind: attempt.unit_kind},
      units,
      state.metrics
    )

    case state.buckets[attempt.reservation_id] do
      nil ->
        # Drain already finalized the reservation with this attempt held.
        Recovery.one(state, {attempt.reservation_id, attempt.fencing_epoch}, self())
        state

      bucket ->
        bucket = %{
          bucket
          | spent_units: bucket.spent_units + units,
            pending: [event | bucket.pending],
            open: Map.delete(bucket.open, attempt.attempt_id)
        }

        state = put_in(state.buckets[bucket.reservation_id], bucket)

        cond do
          map_size(bucket.open) == 0 and
              (bucket.allocated == bucket.granted_units or
                 state.current != bucket.reservation_id) ->
            close(state, bucket)

          state.step == 1 or bucket.allocated == bucket.authorized_through_units ->
            {_, state} = flush_bucket(state, bucket, :partial, Recovery.zero())
            state

          true ->
            state
        end
    end
  end

  defp close(state, bucket) do
    {_, state} = flush_bucket(state, bucket, :close, Recovery.zero())
    state
  end

  # A sequence identifies the entire request, including final and open attempts.
  # Keep the original payload even if another call completes before the retry.
  defp flush_bucket(state, bucket, mode, totals) do
    idle = map_size(bucket.open) == 0
    final = mode == :close or (mode == :sweep and idle and bucket.pending == [])
    request = bucket.retry || settlement(bucket, bucket.authorized_through_units, final)
    n = length(request.usage_events)

    case settle(state, bucket, request) do
      {:ok, updated} ->
        totals = %{totals | recovered: totals.recovered + n}

        cond do
          request.final ->
            {totals, forget(state, updated)}

          updated.pending != [] or mode == :close or (mode == :sweep and idle) ->
            flush_bucket(state, updated, mode, totals)

          true ->
            {totals, put_in(state.buckets[bucket.reservation_id], updated)}
        end

      {:error, :fenced} ->
        {%{recovered: totals.recovered + n, late_debits: totals.late_debits + n},
         forget(state, bucket)}

      {:error, _} ->
        {totals, put_in(state.buckets[bucket.reservation_id], %{bucket | retry: request})}
    end
  end

  defp forget(state, bucket) do
    :ok = Outbox.retire_reservation(bucket.reservation_id, bucket.fencing_epoch, state.outbox)
    if bucket.abandoned != [], do: abandon_attempts(state, bucket, bucket.abandoned)
    :ets.delete(state.live, bucket.reservation_id)
    current = if state.current == bucket.reservation_id, do: nil, else: state.current
    %{state | current: current, buckets: Map.delete(state.buckets, bucket.reservation_id)}
  end

  defp abandon(bucket), do: %{bucket | abandoned: Map.keys(bucket.open)}

  # Only after the ledger holds the estimate for good.
  defp abandon_attempts(state, reservation, ids) do
    for id <- ids, do: :ok = Outbox.abandon_attempt(id, state.outbox)
    %{reservation_id: id, fencing_epoch: epoch} = reservation
    :ok = Outbox.retire_reservation(id, epoch, state.outbox)
  end

  defp settlement(bucket, watermark, final) do
    %{
      reservation_id: bucket.reservation_id,
      fencing_epoch: bucket.fencing_epoch,
      settle_seq: bucket.settle_seq + 1,
      spent_units: bucket.spent_units,
      authorized_through_units: watermark,
      final: final,
      usage_events: Enum.reverse(bucket.pending),
      unresolved_attempt_ids: Enum.sort(Map.keys(bucket.open)),
      unresolved_worst_case_units: bucket.open
    }
  end

  defp settle(state, bucket, request) do
    case Ledger.rpc(state, :settle, request, bucket.charge_token) do
      {:ok, ack}
      when ack.settle_seq == request.settle_seq and
             ack.authorized_through_units == request.authorized_through_units and
             ack.final == request.final ->
        Ledger.acknowledge(state, request)

        {:ok,
         %{
           bucket
           | settle_seq: ack.settle_seq,
             authorized_through_units: ack.authorized_through_units,
             expires_at_ms: Ledger.expiry(ack),
             retry: nil,
             pending: Enum.drop(bucket.pending, -length(request.usage_events))
         }}

      {:ok, _} ->
        {:error, :invalid_ack}

      {:error, :fenced} ->
        Ledger.acknowledge(state, request)
        {:error, :fenced}

      {:error, _} = error ->
        error
    end
  end
end
