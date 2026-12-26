defmodule Mesh.Meter.Recovery do
  @moduledoc """
  Closes the reservations that only the journal still knows, after a restart or
  a drain. Each reservation has one owner in the :live table: the worker of its
  bucket or one recovery. So a replay never races the worker of the bucket.
  """
  alias Mesh.Meter.{Ledger, Outbox}

  @parallel 8
  # A caller that never settled gets this long after its token has expired.
  @grace_s 3_600

  def grace_s, do: @grace_s

  @spec run(map(), pid()) :: %{recovered: non_neg_integer(), late_debits: non_neg_integer()}
  def run(ctx, owner) do
    {checkpoints, attempts} = Outbox.recovery_state(ctx.outbox)

    # A partially used bucket may have only a checkpoint after compaction.
    (Map.keys(checkpoints) ++ Enum.map(attempts, &{&1.reservation_id, &1.fencing_epoch}))
    |> Enum.uniq()
    |> Task.async_stream(&one(ctx, &1, owner), max_concurrency: @parallel, timeout: :infinity)
    |> Enum.reduce(zero(), fn {:ok, {_, totals}}, acc -> add(acc, totals) end)
  end

  def zero, do: %{recovered: 0, late_debits: 0}

  def add(a, b),
    do: %{recovered: a.recovered + b.recovered, late_debits: a.late_debits + b.late_debits}

  @doc "Closes one reservation. :busy means that another process owns it."
  @spec one(map(), {String.t(), non_neg_integer()}, pid()) :: {:closed | :open | :busy, map()}
  def one(ctx, {id, epoch}, owner) do
    if :ets.insert_new(ctx.live, {id, owner}) do
      try do
        # Read after the claim, because the last owner can have settled since.
        {checkpoint, attempts} = Outbox.reservation_state(id, epoch, ctx.outbox)
        replay(ctx, {id, epoch}, checkpoint, attempts)
      after
        :ets.delete(ctx.live, id)
      end
    else
      {:busy, zero()}
    end
  end

  defp replay(_, _, nil, []), do: {:closed, zero()}

  # Replay all counters for the reservation, including earlier acknowledged
  # charges. Only pending events need retransmission. Keep unknown calls held.
  defp replay(ctx, {id, epoch}, checkpoint, attempts) do
    checkpoint = checkpoint || %{settled_units: 0, settled_seq: 0}
    attempts = Enum.sort_by(attempts, & &1.attempt_id)
    pending = for a <- attempts, a.status == :finished, do: a.usage_event

    open =
      for a <- attempts, a.status == :in_flight, into: %{}, do: {a.attempt_id, a.worst_case_units}

    if pending == [] and checkpoint[:final] == true do
      for a <- attempts, abandoned?(a), do: :ok = Outbox.abandon_attempt(a.attempt_id, ctx.outbox)
      :ok = Outbox.retire_reservation(id, epoch, ctx.outbox)
      {:closed, zero()}
    else
      last_seq =
        Enum.reduce(attempts, checkpoint.settled_seq, &max(Map.get(&1, :settle_seq, 0), &2))

      watermark =
        Enum.reduce(attempts, checkpoint[:watermark] || checkpoint.settled_units, fn a, acc ->
          max(Map.get(a, :authorized_through_units, 0), acc)
        end)

      request = %{
        reservation_id: id,
        fencing_epoch: epoch,
        # Each new cost changes the request. A lost reply can hide the sequence
        # of the last one, so the next request needs a higher sequence.
        settle_seq: last_seq + length(attempts) + length(pending) + 1,
        spent_units: checkpoint.settled_units + Enum.sum_by(attempts, & &1.actual_units),
        authorized_through_units: watermark,
        usage_events: pending,
        unresolved_attempt_ids: Enum.sort(Map.keys(open)),
        unresolved_worst_case_units: open,
        final: true
      }

      n = length(pending)

      case Ledger.rpc(ctx, :settle, request) do
        {:ok, %{final: true, settle_seq: seq, authorized_through_units: ^watermark}}
        when seq > last_seq and seq <= request.settle_seq ->
          # The ledger echoes its committed sequence after an ACK is lost.
          Ledger.acknowledge(ctx, %{request | settle_seq: seq})
          :ok = Outbox.retire_reservation(id, epoch, ctx.outbox)
          {:closed, %{recovered: n, late_debits: 0}}

        {:error, :fenced} ->
          # MeterService records pre-dispatch events before reporting a stale epoch.
          Ledger.acknowledge(ctx, request)
          :ok = Outbox.retire_reservation(id, epoch, ctx.outbox)
          {:closed, %{recovered: n, late_debits: n}}

        _ ->
          {:open, zero()}
      end
    end
  end

  # The ledger holds the estimate of such an attempt for good. Only attempts
  # of admit_attempt/2 carry the end of their token.
  defp abandoned?(%{status: :in_flight, exp: exp}) when is_integer(exp),
    do: exp + @grace_s < System.system_time(:second)

  defp abandoned?(_), do: false
end
