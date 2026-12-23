defmodule Mesh.XdsSup do
  @moduledoc "Restart discovery when its route owner restarts."
  use Supervisor
  alias Mesh.{RouteSync, XDS}

  def start_link(opts \\ []) do
    Supervisor.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  @impl true
  def init(opts) do
    ingress = if opts[:config], do: opts[:config].wedges.ingress, else: %{}
    sync = opts[:route_sync] || RouteSync
    table = opts[:route_table] || :mesh_route_sync
    ttl = opts[:lease_ttl_ms] || ingress[:lease_ttl_ms] || 20_000
    domain = opts[:sandbox_domain] || ingress[:sandbox_domain] || "mesh.localhost"
    opts = Keyword.merge(opts, route_sync: sync, route_table: table, sandbox_domain: domain)

    children = [
      {RouteSync, Keyword.merge(opts, name: sync, lease_ttl_ms: ttl)},
      {XDS, Keyword.merge(opts, name: opts[:xds] || XDS, ttl_ms: opts[:ttl_ms] || ttl)}
    ]

    Supervisor.init(children, strategy: :rest_for_one)
  end
end
