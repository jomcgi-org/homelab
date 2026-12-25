defmodule Mesh.Frontend do
  @moduledoc "Connect optional single-node applications to the mesh APIs."
  alias Mesh.Frontend.{ACP, Room}
  alias Mesh.{Provisioner, RouteSync, Runtime}

  def worker(:acp, opts) do
    acp = [
      name: opts[:acp] || ACP,
      provisioner: opts[:provisioner] || Provisioner,
      actor_resolver: opts[:actor_resolver],
      runtime: Runtime.adapter(opts)
    ]

    {ACP, acp ++ shared(opts)}
  end

  def worker(:room, opts), do: {Room, [name: opts[:room] || Room] ++ shared(opts)}

  defp shared(opts) do
    [
      route_sync: opts[:route_sync] || RouteSync,
      route_table: opts[:route_table] || :mesh_route_sync,
      policy_table: opts[:table] || :mesh_policy_store
    ]
  end
end
