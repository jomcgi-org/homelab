defmodule Mesh.AuditSup do
  @moduledoc "Isolates audit restarts from sessions under the root rest_for_one supervisor."
  use Supervisor

  def start_link(opts \\ []) do
    Supervisor.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  @impl true
  def init(opts) do
    worker_opts =
      opts
      |> Keyword.take([:capacity, :sink_status, :sink_fun, :spool_dir, :metrics_table, :fail_closed_actions])
      |> Keyword.put(:name, Keyword.get(opts, :audit_name, Mesh.Audit))

    child =
      Supervisor.child_spec({Mesh.Audit, worker_opts},
        start: {__MODULE__, :start_audit, [worker_opts]}
      )

    Supervisor.init([child], strategy: :one_for_one, max_restarts: 1_000, max_seconds: 1)
  end

  # Bound starts to 40 per second, below the supervisor restart limit even
  # if the sink fails immediately after each start.
  @doc false
  def start_audit(opts) do
    Process.sleep(25)
    Mesh.Audit.start_link(opts)
  end
end
