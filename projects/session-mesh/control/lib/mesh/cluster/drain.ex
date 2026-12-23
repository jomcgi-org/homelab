defmodule Mesh.Cluster.Drain do
  @moduledoc "Stop local admission before moving live sessions to healthy peers."
  alias Mesh.{Cluster, Session, SessionSup}

  @type result :: %{
          handed_off: non_neg_integer(),
          failed: non_neg_integer(),
          target_nodes: [node()]
        }

  # Both branches share the same wall-clock budget. The broker can wait
  # indefinitely on its ledger, so never run its drain in the application master.
  def shutdown(opts) do
    budget = opts[:drain_deadline_ms] || opts[:deadline_ms] || 5_000
    deadline = System.monotonic_time(:millisecond) + budget
    cluster = opts[:cluster] || Cluster
    broker = opts[:meter_broker] || Mesh.Meter.Broker

    jobs = [
      fn ->
        if GenServer.whereis(cluster) do
          drain(Keyword.put(opts, :deadline_ms, remaining(deadline)))
        end
      end,
      fn ->
        if GenServer.whereis(broker), do: Mesh.Meter.Broker.drain(broker)
      end
    ]

    tasks = Enum.map(jobs, fn job -> Task.async(fn -> safe_drain(job) end) end)
    Task.yield_many(tasks, timeout: remaining(deadline), on_timeout: :kill_task)
    :ok
  end

  defp safe_drain(job) do
    job.()
  catch
    _, _ -> {:error, :unavailable}
  end

  @spec drain(keyword()) :: {:ok, result()} | {:error, atom()}
  def drain(opts \\ []) do
    :ok = Cluster.set_draining(true, opts[:cluster_server] || opts[:cluster] || Cluster)
    budget = opts[:deadline_ms] || 5_000
    deadline = System.monotonic_time(:millisecond) + budget
    # Reserve at least half the window for sessions when discovery stalls.
    discovery_ms = min(opts[:timeout_ms] || 1_000, div(budget, 2))
    targets = targets(Keyword.put(opts, :timeout_ms, discovery_ms))
    pids = SessionSup.local_sessions(opts)

    # A slow session must not consume the entire handoff window for its peers.
    jobs = Enum.zip(pids, Stream.cycle(if targets == [], do: [nil], else: targets))

    tasks =
      for {pid, target} <- jobs, do: Task.async(fn -> transfer(pid, target, opts, deadline) end)

    results = Task.yield_many(tasks, timeout: remaining(deadline), on_timeout: :kill_task)
    count = Enum.count(results, fn {_, result} -> result == {:ok, :ok} end)

    {:ok,
     %{
       handed_off: count,
       failed: length(pids) - count,
       target_nodes: Enum.take(targets, length(pids))
     }}
  catch
    :exit, _ -> {:error, :unavailable}
  end

  defp targets(opts) do
    case opts[:targets] do
      nil ->
        Cluster.peers(opts)

      [] ->
        []

      requested ->
        healthy = Cluster.peers(opts)
        Enum.filter(Enum.uniq(requested), &(&1 in healthy))
    end
  end

  defp transfer(pid, nil, _, _) do
    Session.drain(pid)
    :failed
  end

  defp transfer(pid, target, opts, deadline) do
    remaining = remaining(deadline)
    timeout = min(opts[:timeout_ms] || remaining, remaining)
    opts = Keyword.merge(opts, timeout_ms: timeout, deadline_ms: remaining)

    case Session.handoff_to_node(pid, target, opts) do
      :ok -> :ok
      {:ok, _} -> :ok
      _ -> :failed
    end
  catch
    :exit, _ -> :failed
  end

  defp remaining(deadline), do: max(0, deadline - System.monotonic_time(:millisecond))
end
