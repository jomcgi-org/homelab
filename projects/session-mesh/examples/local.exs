# Compose shares a network namespace with Envoy. Keep the proxy and sandbox private.
{:ok, opts} = Mesh.Application.options()
true = opts[:config].wedges.ingress.local_dev_only

mode =
  Map.fetch!(
    %{"ext_authz" => :ext_authz, "rds" => :rds},
    System.get_env("MESH_INGRESS_MODE", "ext_authz")
  )

count = String.to_integer(System.get_env("ROUTES", "100"))
true = count in [100, 1000, 3000]
opts =
  opts
  |> put_in([:config, Access.key!(:wedges), :ingress, :mode], mode)
  |> put_in([:config, Access.key!(:wedges), :ingress, :experimental_rds], mode == :rds)
Application.put_env(:session_mesh, :start_supervisor, false, persistent: true)
{:ok, _} = Application.ensure_all_started(:session_mesh)
{:ok, _} = Bandit.start_link(plug: Mesh.DevIngress.Sandbox, ip: {127, 0, 0, 1}, port: 9001)
{:ok, _} = Mesh.Supervisor.start_link(Keyword.merge(opts, proxy_port: 4001, envoy_port: 8080))

for index <- 1..count do
  {:ok, _} =
    Mesh.RouteSync.put_route(%{
      route_id: Integer.to_string(index, 16) |> String.downcase() |> String.pad_leading(32, "0"),
      tenant_id: "t1",
      shard: "dev",
      owner_actor_id: "bob",
      owner_actor_uid: "uid-bob",
      owner_zone: "reviewer",
      activation_id: "activation-bob",
      upstream_url: "http://127.0.0.1:9001"
    })
end

# Publish only the public listener. The admin socket stays on loopback.
bootstrap = Mesh.XDS.envoy_bootstrap_yaml(mode) |> YamlElixir.read_from_string!()
listener = ["static_resources", "listeners", Access.at(0), "address", "socket_address", "address"]
bootstrap = put_in(bootstrap, listener, "0.0.0.0")
# Envoy's default connection limit is below the 2,000-stream workload.
bootstrap =
  update_in(bootstrap, ["static_resources", "clusters", Access.all()], fn cluster ->
    Map.put(cluster, "circuit_breakers", %{
      thresholds: [%{max_connections: 8192, max_requests: 8192}]
    })
  end)

File.write!("/run/mesh/envoy.yaml", Jason.encode!(bootstrap))

Process.sleep(:infinity)
