defmodule Mesh.Meter.Outbox do
  @moduledoc """
  Single-writer attempt journal. Put data_dir on persistent storage and give
  each broker its own directory. Each acknowledged transition has reached
  disk. Replay discards only a torn final write and rejects corrupt records.
  """
  use GenServer

  # Load the journal vocabulary before safe decoding on a cold VM. Only
  # attribution and counters belong here, never a token or provider response.
  @attempt_fields ~w(attempt_id reservation_id fencing_epoch authorized_through_units settle_seq
    jti subjects unit_kind worst_case_units request_hash session_id trace_id actor_uid
    activation_id model workload_asserted cache_key)a
  @event_fields ~w(usage_event_id attempt_id subjects session_id trace_id actor_uid activation_id
    tokens kind)a
  @token_fields ~w(model input_tokens cached_tokens output_tokens reasoning_tokens)a

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  def record_attempt(attempt, opts \\ []), do: call(opts, {:record, attempt})

  def complete_attempt(id, units, event, opts \\ []),
    do: call(opts, {:complete, id, units, event})

  def mark_settled(ids, opts \\ []), do: call(opts, {:settled, ids})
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
    {:ok, %{file: file, attempts: replay(file, %{}, 0)}}
  end

  @impl true
  def terminate(_, state), do: :file.close(state.file)

  @impl true
  def handle_call(:all, _, state), do: {:reply, Map.values(state.attempts), state}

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

  def handle_call({:complete, id, units, event}, _, state) do
    event = Map.take(event, @event_fields)

    event =
      if is_map(event[:tokens]),
        do: %{event | tokens: Map.take(event.tokens, @token_fields)},
        else: event

    case state.attempts[id] do
      nil -> {:reply, {:error, :not_found}, state}
      %{status: :in_flight} -> commit({:complete, id, units, event}, state)
      %{actual_units: ^units, usage_event: ^event} -> {:reply, :ok, state}
      _ -> {:reply, {:error, :conflict}, state}
    end
  end

  def handle_call({:settled, ids} = op, _, state) do
    if Enum.all?(ids, &Map.has_key?(state.attempts, &1)),
      do: commit(op, state),
      else: {:reply, {:error, :not_found}, state}
  end

  defp commit(op, state) do
    attempts = apply_record(op, state.attempts)
    data = :erlang.term_to_binary(op)
    :ok = :file.write(state.file, [<<byte_size(data)::32, :erlang.crc32(data)::32>>, data])
    :ok = :file.datasync(state.file)
    {:reply, :ok, %{state | attempts: attempts}}
  end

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

  defp apply_record({:record, attempt}, attempts) do
    entry = Map.merge(attempt, %{status: :in_flight, actual_units: 0, usage_event: nil})
    Map.put(attempts, attempt.attempt_id, entry)
  end

  defp apply_record({:complete, id, units, event}, attempts) do
    Map.update!(attempts, id, &%{&1 | status: :finished, actual_units: units, usage_event: event})
  end

  defp apply_record({:settled, ids}, attempts) do
    Enum.reduce(ids, attempts, fn id, acc -> put_in(acc[id].status, :settled) end)
  end
end
