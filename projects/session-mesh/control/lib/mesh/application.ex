defmodule Mesh.Application do
  use Application

  @impl true
  def start(_type, _args) do
    Mesh.Ingress.Headers.init_key()

    if Application.get_env(:session_mesh, :start_supervisor, true) do
      with {:ok, opts} <- options(),
           {:ok, pid} <- Mesh.Supervisor.start_link(opts) do
        shutdown = Keyword.take(opts, [
          :cluster, :sessions, :pg, :meter_broker, :drain_deadline_ms, :deadline_ms, :timeout_ms
        ])

        {:ok, pid, shutdown}
      end
    else
      Supervisor.start_link([], strategy: :one_for_one)
    end
  end

  @impl true
  def prep_stop(opts) when is_list(opts) do
    Mesh.Cluster.Drain.shutdown(opts)
    opts
  end

  def prep_stop(state), do: state

  def options do
    opts = Application.get_env(:session_mesh, :options, [])

    with {:ok, opts} <- config(opts),
         {:ok, opts} <- policy(opts) do
      {:ok, meter_data_dir(opts)}
    end
  end

  defp policy(opts) do
    case System.get_env("MESH_POLICY") do
      nil ->
        {:ok, opts}

      "" ->
        {:ok, opts}

      path ->
        with {:ok, policy} <- YamlElixir.read_from_file(path),
             do: {:ok, Keyword.put(opts, :initial_policy, policy)}
    end
  end

  defp meter_data_dir(opts) do
    case System.get_env("MESH_METER_DATA_DIR") do
      nil -> opts
      "" -> opts
      dir -> Keyword.put_new(opts, :meter_data_dir, dir)
    end
  end

  defp config(opts) do
    case System.get_env("MESH_CONFIG") do
      nil ->
        {:ok, Keyword.put_new(opts, :config, Mesh.Config.default())}

      path ->
        with {:ok, config} <- Mesh.Config.load_yaml(path),
             do: {:ok, Keyword.put(opts, :config, config)}
    end
  end
end
