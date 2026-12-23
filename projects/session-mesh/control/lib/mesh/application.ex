defmodule Mesh.Application do
  use Application

  @impl true
  def start(_type, _args) do
    if Application.get_env(:session_mesh, :start_supervisor, true) do
      with {:ok, opts} <- options() do
        Mesh.Supervisor.start_link(opts)
      end
    else
      Supervisor.start_link([], strategy: :one_for_one)
    end
  end

  def options do
    opts = Application.get_env(:session_mesh, :options, [])

    with {:ok, opts} <- config(opts) do
      case System.get_env("MESH_POLICY") do
        nil ->
          {:ok, opts}

        path ->
          with {:ok, policy} <- YamlElixir.read_from_file(path),
               do: {:ok, Keyword.put(opts, :initial_policy, policy)}
      end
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
