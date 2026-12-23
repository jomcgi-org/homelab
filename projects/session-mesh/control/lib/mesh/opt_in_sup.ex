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

    children =
      if config.wedges.ingress.enabled do
        ingress = config.wedges.ingress
        opts = Keyword.put(opts, :config, config)

        children ++
          [
            {Mesh.XdsSup, Keyword.put(opts, :name, opts[:xds_sup] || Mesh.XdsSup)},
            isolated(Mesh.Ingress.Login,
              name: opts[:ingress_login] || Mesh.Ingress.Login,
              auth_host: ingress.auth_host,
              mesh_issuer: ingress.mesh_issuer,
              keys_server: opts[:keys_server] || Mesh.Keys
            ),
            isolated(
              Mesh.Ingress.WakeGate,
              Keyword.put(opts, :name, opts[:wake_gate] || Mesh.Ingress.WakeGate)
            ),
            isolated(
              Mesh.StreamProxy,
              Keyword.merge(opts,
                name: opts[:stream_proxy] || Mesh.StreamProxy,
                lease_ttl_ms: ingress.lease_ttl_ms,
                auto_renew: true
              )
            )
          ]
      else
        children
      end

    Supervisor.init(children, strategy: :one_for_one, max_restarts: 1_000, max_seconds: 1)
  end

  defp isolated(module, opts) do
    %{
      id: module,
      type: :supervisor,
      start: {Supervisor, :start_link, [[{module, opts}], [strategy: :one_for_one]]}
    }
  end

  @doc false
  def start_feature(_feature) do
    Process.sleep(25)
    Supervisor.start_link([], strategy: :one_for_one)
  end
end
