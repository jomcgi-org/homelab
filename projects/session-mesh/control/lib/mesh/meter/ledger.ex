defmodule Mesh.Meter.Ledger do
  @moduledoc """
  Ledger calls of the broker workers. Each RPC runs in its own process, so a
  connection that never answers ends at the deadline of the worker.
  """
  alias Mesh.Metrics
  alias Mesh.Meter.Outbox

  # The adapter ends an RPC first. This margin covers its connection setup.
  @margin_ms 6_000

  @spec rpc(map(), :reserve | :settle, map(), String.t() | nil) :: {:ok, map()} | {:error, atom()}
  def rpc(ctx, method, params, token \\ nil) do
    opts = if token, do: Keyword.put(ctx.rpc, :charge_token, token), else: ctx.rpc
    reply = invoke(ctx.adapter, method, params, opts)

    result =
      case reply do
        {:ok, _} -> :ok
        {:error, reason} -> reason
      end

    case method do
      :reserve ->
        labels = %{unit_kind: params.unit_kind, result: result}
        Metrics.inc(:session_mesh_meter_reserve_total, labels, 1, ctx.metrics)

      :settle ->
        Metrics.inc(:session_mesh_meter_settle_total, %{result: result}, 1, ctx.metrics)
    end

    reply
  end

  defp invoke(adapter, method, params, opts) do
    parent = self()
    ref = make_ref()

    {pid, monitor} =
      spawn_monitor(fn -> send(parent, {ref, call(adapter, method, params, opts)}) end)

    receive do
      {^ref, reply} ->
        Process.demonitor(monitor, [:flush])
        reply

      {:DOWN, ^monitor, :process, ^pid, _} ->
        {:error, :ledger_unavailable}
    after
      (opts[:timeout] || 5_000) + @margin_ms ->
        Process.exit(pid, :kill)
        Process.demonitor(monitor, [:flush])

        # The reply can arrive just before the kill.
        receive do
          {^ref, reply} -> reply
        after
          0 -> {:error, :ledger_unavailable}
        end
    end
  end

  defp call(adapter, method, params, opts) do
    case apply(adapter, method, [params, opts]) do
      {:error, reason} when reason in [:unavailable, :timeout] -> {:error, :ledger_unavailable}
      other -> other
    end
  catch
    :exit, _ -> {:error, :ledger_unavailable}
  end

  def expiry(%{expires_at_ms: ms}) when is_integer(ms), do: ms

  def expiry(%{expires_at: %{seconds: s} = timestamp}),
    do: s * 1000 + div(Map.get(timestamp, :nanos, 0), 1_000_000)

  def expiry(%{expires_at: %DateTime{} = dt}), do: DateTime.to_unix(dt, :millisecond)
  def expiry(_), do: 0

  @doc "Journals an acknowledged settlement."
  def acknowledge(_, %{usage_events: [], final: false}), do: :ok
  def acknowledge(ctx, request), do: :ok = Outbox.acknowledge(request, ctx.outbox)

  def random_id, do: Base.url_encode64(:crypto.strong_rand_bytes(16), padding: false)

  @doc "An opaque identifier that the same input always gives."
  def derived_id(term) do
    data = :erlang.term_to_binary(term, [:deterministic])
    Base.url_encode64(:crypto.hash(:sha256, data), padding: false)
  end
end
