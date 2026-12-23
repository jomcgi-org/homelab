defmodule Mesh.OptInSup do
  @moduledoc "Each enabled extension gets its own supervisor. Disabled features have no children."
  use Supervisor

  def start_link(opts \\ [])
  def start_link(%Mesh.Config{} = config), do: start_link(config: config)

  def start_link(opts) do
    Supervisor.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  @impl true
  def init(opts) do
    config = Keyword.get(opts, :config, Mesh.Config.default())

    children =
      for {feature, %{enabled: true}} <- config.extensions do
        %{id: feature, type: :supervisor, start: {__MODULE__, :start_feature, [feature]}}
      end

    Supervisor.init(children, strategy: :one_for_one, max_restarts: 1_000, max_seconds: 1)
  end

  @doc false
  def start_feature(_feature) do
    Process.sleep(25)
    Supervisor.start_link([], strategy: :one_for_one)
  end
end
