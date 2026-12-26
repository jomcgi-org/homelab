defmodule Mesh.Meter.Outbox do
  @moduledoc """
  Single-writer attempt journal. Put data_dir on persistent storage and give
  each broker its own directory. Each acknowledged transition has reached
  disk. Replay discards only a torn final write and rejects corrupt records.

  An entry of :charges is the part of a cost above its reservation. It stays
  until the ledger has taken it in a reservation of its own.
  """
  use GenServer

  # Load the journal vocabulary before safe decoding on a cold VM. Only
  # attribution and counters belong here, never a token or provider response.
  @attempt_fields ~w(attempt_id reservation_id fencing_epoch authorized_through_units settle_seq
    jti subjects unit_kind worst_case_units request_hash session_id trace_id actor_uid
    activation_id model workload_asserted cache_key tenant_id request_id credential_source exp)a
  @event_fields ~w(usage_event_id attempt_id subjects session_id trace_id actor_uid activation_id
    tokens kind)a
  @token_fields ~w(model input_tokens cached_tokens output_tokens reasoning_tokens)a
  @charge_fields ~w(charge_id unit_kind units cost_basis claims reservation_id fencing_epoch)a
  @claim_fields ~w(jti exp tenant_id subjects limits session_id actor_uid activation_id
    request_id trace_id workload_asserted)a

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  def record_attempt(attempt, opts \\ []), do: call(opts, {:record, attempt})

  def complete_attempt(id, units, event, opts \\ []),
    do: call(opts, {:complete, id, units, event})

  @doc "Completes an attempt and records the charge for its overage in one write."
  def complete_attempt_with_charge(id, units, event, charge, opts \\ []),
    do: call(opts, {:complete, id, units, event, charge})

  @doc "Drops an attempt whose unknown outcome the ledger now holds."
  def abandon_attempt(id, opts \\ []), do: call(opts, {:abandon, id})

  def put_charge(charge, opts \\ []), do: call(opts, {:put_charge, charge})
  def delete_charge(id, opts \\ []), do: call(opts, {:delete_charge, id})
  def charges(opts \\ []), do: call(opts, :charges)
  def fetch_charge(id, opts \\ []), do: call(opts, {:fetch_charge, id})
  def fetch_attempt(id, opts \\ []), do: call(opts, {:fetch, id})

  def mark_settled(ids, opts \\ []), do: call(opts, {:settled, ids})

  def acknowledge(request, opts \\ []) do
    ids = Enum.map(request.usage_events, & &1.attempt_id)
    key = {request.reservation_id, request.fencing_epoch}
    ack = Map.take(request, [:final, :settle_seq, :authorized_through_units, :unresolved_attempt_ids])
    call(opts, {:ack, key, ids, ack})
  end

  def retire_reservation(reservation_id, fencing_epoch, opts \\ []),
    do: call(opts, {:retire, {reservation_id, fencing_epoch}})

  def recovery_state(opts \\ []), do: call(opts, :recovery_state)

  @doc "The checkpoint, or nil, and the unsettled attempts of one reservation."
  def reservation_state(reservation_id, fencing_epoch, opts \\ []),
    do: call(opts, {:reservation_state, {reservation_id, fencing_epoch}})

  def pending_attempts(opts \\ []), do: call(opts, :pending)
  def all_attempts(opts \\ []), do: call(opts, :all)

  def in_flight_attempt_ids(reservation_id, opts \\ []),
    do: call(opts, {:in_flight, reservation_id})

  defp call(opts, message) do
    server = opts[:outbox] || opts[:meter_outbox] || opts[:server] || __MODULE__
    GenServer.call(server, message, :infinity)
  end

  @impl true
  def init(opts) do
    dir =
      opts[:data_dir] ||
        Path.join(
          System.tmp_dir!(),
          "mesh-meter-#{System.pid()}-#{System.unique_integer([:positive])}"
        )

    File.mkdir_p!(dir)
    path = Path.expand("attempts.log", dir)
    {:ok, file} = :file.open(path, [:raw, :binary, :read, :write])
    initial = %{attempts: %{}, checkpoints: %{}, charges: %{}, settled_count: 0}
    journal = replay(file, initial, 0)
    threshold = Keyword.get(opts, :compact_threshold, 256)

    {:ok, compact(Map.merge(journal, %{file: file, path: path, threshold: threshold}))}
  end

  @impl true
  def terminate(_, state), do: :file.close(state.file)

  @impl true
  def handle_call(:all, _, state), do: {:reply, Map.values(state.attempts), state}

  def handle_call(:recovery_state, _, state) do
    pending = for {_, a} <- state.attempts, a.status != :settled, do: a
    {:reply, {state.checkpoints, pending}, state}
  end

  def handle_call({:reservation_state, key}, _, state) do
    pending =
      for {_, a} <- state.attempts,
          a.status != :settled,
          {a.reservation_id, a.fencing_epoch} == key,
          do: a

    {:reply, {state.checkpoints[key], pending}, state}
  end

  def handle_call({:fetch, id}, _, state), do: {:reply, state.attempts[id], state}
  def handle_call(:charges, _, state), do: {:reply, Map.values(state.charges), state}
  def handle_call({:fetch_charge, id}, _, state), do: {:reply, state.charges[id], state}

  def handle_call({:put_charge, charge}, _, state),
    do: commit({:charge, charge.charge_id, charge_entry(charge)}, state)

  def handle_call({:delete_charge, id}, _, state) do
    if state.charges[id], do: commit({:charge, id, nil}, state), else: {:reply, :ok, state}
  end

  # A settled entry without an event adds no spend. Readers of an older
  # version know this record.
  def handle_call({:abandon, id}, _, state) do
    case state.attempts[id] do
      %{status: :in_flight} -> commit({:settled, [id]}, state)
      _ -> {:reply, :ok, state}
    end
  end

  def handle_call(:pending, _, state) do
    pending = for {_, a} <- state.attempts, a.status != :settled, do: a
    {:reply, pending, state}
  end

  def handle_call({:in_flight, reservation}, _, state) do
    ids =
      for {id, a} <- state.attempts,
          a.status == :in_flight,
          a.reservation_id == reservation,
          do: id

    {:reply, ids, state}
  end

  def handle_call({:record, %{attempt_id: id} = attempt}, _, state) do
    if Map.has_key?(state.attempts, id) do
      {:reply, {:error, :conflict}, state}
    else
      subjects = Enum.map(attempt.subjects, &Map.take(&1, [:kind, :id]))
      entry = attempt |> Map.take(@attempt_fields) |> Map.put(:subjects, subjects)
      commit({:record, entry}, state)
    end
  end

  def handle_call({:complete, id, units, event, charge}, _, state) do
    case state.attempts[id] do
      nil ->
        {:reply, {:error, :not_found}, state}

      %{status: :in_flight} ->
        commit({:complete, id, units, event_entry(event), charge_entry(charge)}, state)

      _ ->
        {:reply, {:error, :conflict}, state}
    end
  end

  def handle_call({:complete, id, units, event}, _, state) do
    event = event_entry(event)

    case state.attempts[id] do
      nil -> {:reply, {:error, :not_found}, state}
      %{status: :in_flight} -> commit({:complete, id, units, event}, state)
      %{actual_units: ^units, usage_event: ^event} -> {:reply, :ok, state}
      _ -> {:reply, {:error, :conflict}, state}
    end
  end

  def handle_call({:ack, key, ids, _ack} = op, _, state) do
    if Enum.all?(ids, fn id ->
         a = state.attempts[id]
         a && a.status == :finished && {a.reservation_id, a.fencing_epoch} == key
       end),
       do: commit(op, state),
       else: {:reply, {:error, :conflict}, state}
  end

  def handle_call({:retire, key} = op, _, state) do
    # A late completion still needs the cumulative spend and watermark.
    retire? =
      Map.has_key?(state.checkpoints, key) and
        not Enum.any?(state.attempts, fn {_, a} ->
          a.status != :settled and {a.reservation_id, a.fencing_epoch} == key
        end)

    if retire?,
      do: commit(op, state),
      else: {:reply, :ok, state}
  end

  def handle_call({:settled, ids} = op, _, state) do
    if Enum.all?(ids, &match?(%{status: :finished}, state.attempts[&1])),
      do: commit(op, state),
      else: {:reply, {:error, :not_found}, state}
  end

  defp event_entry(event) do
    event = Map.take(event, @event_fields)

    if is_map(event[:tokens]),
      do: %{event | tokens: Map.take(event.tokens, @token_fields)},
      else: event
  end

  defp charge_entry(charge) do
    charge
    |> Map.take(@charge_fields)
    |> Map.update!(:claims, &Map.take(&1, @claim_fields))
  end

  defp commit(op, state) do
    updated = apply_record(op, state)
    write(state.file, op)
    {:reply, :ok, compact(updated)}
  end

  defp write(file, op) do
    data = :erlang.term_to_binary(op)
    :ok = :file.write(file, [<<byte_size(data)::32, :erlang.crc32(data)::32>>, data])
    :ok = :file.datasync(file)
  end

  defp compact(%{settled_count: n, threshold: threshold} = state) when n >= threshold do
    pending = Map.reject(state.attempts, fn {_, a} -> a.status == :settled end)
    tmp = state.path <> ".new"
    {:ok, file} = :file.open(tmp, [:raw, :binary, :write])
    write(file, checkpoint_record(state, pending))
    :ok = File.rename(tmp, state.path)
    :ok = :file.close(state.file)
    %{state | attempts: pending, file: file, settled_count: 0}
  end

  defp compact(state), do: state

  # Without charges the record stays readable for an older version.
  defp checkpoint_record(%{charges: charges} = state, pending) when charges == %{},
    do: {:checkpoint, state.checkpoints, pending}

  defp checkpoint_record(state, pending),
    do: {:checkpoint, state.checkpoints, pending, state.charges}

  defp replay(file, attempts, offset) do
    case :file.read(file, 8) do
      :eof ->
        attempts

      {:ok, <<length::32, crc::32>>} ->
        case :file.read(file, length) do
          {:ok, data} when byte_size(data) == length ->
            ^crc = :erlang.crc32(data)
            op = :erlang.binary_to_term(data, [:safe])
            replay(file, apply_record(op, attempts), offset + 8 + length)

          {:ok, _short} ->
            trim_tail(file, offset, attempts)

          :eof ->
            trim_tail(file, offset, attempts)
        end

      {:ok, _short} ->
        trim_tail(file, offset, attempts)
    end
  end

  defp trim_tail(file, offset, attempts) do
    {:ok, ^offset} = :file.position(file, offset)
    :ok = :file.truncate(file)
    attempts
  end

  defp apply_record({:checkpoint, checkpoints, pending}, state),
    do: apply_record({:checkpoint, checkpoints, pending, %{}}, state)

  defp apply_record({:checkpoint, checkpoints, pending, charges}, state) do
    %{
      state
      | attempts: pending,
        checkpoints: checkpoints,
        charges: charges,
        settled_count: 0
    }
  end

  defp apply_record({:charge, id, nil}, state) do
    %{state | charges: Map.delete(state.charges, id), settled_count: state.settled_count + 1}
  end

  defp apply_record({:charge, id, charge}, state), do: put_in(state.charges[id], charge)

  # The charge leaves the journal first, but a repeated outcome needs its units.
  defp apply_record({:complete, id, units, event, charge}, state) do
    state = apply_record({:complete, id, units, event}, state)
    state = put_in(state.attempts[id][:overage_units], charge.units)
    apply_record({:charge, charge.charge_id, charge}, state)
  end

  defp apply_record({:record, attempt}, state) do
    entry = Map.merge(attempt, %{status: :in_flight, actual_units: 0, usage_event: nil})
    put_in(state.attempts[attempt.attempt_id], entry)
  end

  defp apply_record({:complete, id, units, event}, state) do
    update_in(state.attempts[id], &%{&1 | status: :finished, actual_units: units, usage_event: event})
  end

  defp apply_record({:retire, key}, state) do
    %{state | checkpoints: Map.delete(state.checkpoints, key), settled_count: state.settled_count + 1}
  end

  defp apply_record({:ack, key, ids, ack}, state) do
    state = apply_record({:settled, ids}, state)

    if ack.final and ack.unresolved_attempt_ids == [] do
      %{state | checkpoints: Map.delete(state.checkpoints, key)}
    else
      state = checkpoint(state, key, 0, ack.settle_seq)

      update_in(state.checkpoints[key], fn checkpoint ->
        Map.merge(checkpoint, %{watermark: ack.authorized_through_units, final: ack.final})
      end)
    end
  end

  # Older journals used :settled without an explicit cumulative sequence.
  defp apply_record({:settled, ids}, state) do
    Enum.reduce(ids, state, fn id, acc ->
      a = acc.attempts[id]

      if a.status == :settled do
        acc
      else
        key = {a.reservation_id, a.fencing_epoch}
        acc = checkpoint(acc, key, a.actual_units, Map.get(a, :settle_seq, 0))
        acc = put_in(acc.attempts[id].status, :settled)
        %{acc | settled_count: acc.settled_count + 1}
      end
    end)
  end

  defp checkpoint(state, key, units, seq) do
    previous = Map.get(state.checkpoints, key, %{settled_units: 0, settled_seq: 0})

    put_in(state.checkpoints[key], %{
      previous
      | settled_units: previous.settled_units + units,
        settled_seq: max(previous.settled_seq, seq)
    })
  end
end
