defmodule Mesh.EnvoyFixture do
  @moduledoc false
  import ExUnit.Assertions
  import ExUnit.Callbacks
  alias Mesh.{Adapter.Stub, Config, DevIngress, RouteSync, TestSupport}
  alias Mesh.Ingress.{EnvoyBootstrap, Hostname}

  def binary do
    System.get_env("ENVOY_BIN") || System.find_executable("envoy")
  end

  def setup_mesh(namespace, dir, plug \\ DevIngress.Sandbox) do
    bin = binary()
    {output, 0} = System.cmd(bin, ["--version"], stderr_to_stdout: true)
    assert output =~ "/1.40.2/"
    ingress = %{
      enabled: true,
      auth_host: "auth.example.net",
      launch_zones: ["reviewer"]
    }
    {:ok, config} = Config.validate(%{wedges: %{ingress: ingress}})

    opts =
      Mesh.Supervisor.names(namespace) ++
        [
          config: config,
          initial_policy: TestSupport.policy(),
          port: 0,
          proxy_port: 0,
          rate_limit: 10_000
        ]

    sup = start_supervised!({Mesh.Supervisor, opts}, id: namespace)
    client = Module.concat(namespace, Client)
    start_supervised!({Finch, name: client}, id: client)

    upstream =
      start_supervised!(
        {Bandit, plug: plug, ip: {127, 0, 0, 1}, port: 0, startup_log: false}
      )

    children = Supervisor.which_children(sup)
    {control_id, control, _, _} = Enum.find(children, &match?({{Bandit, _}, _, _, _}, &1))
    {_, proxy, _, _} = List.keyfind(children, :mesh_stream_proxy, 0)
    principal = %{TestSupport.principal("a", "client") | groups: ["readers", "private"]}
    Stub.put_token(opts[:stub], "a", principal)

    route = %{
      route_id: Hostname.mint_route_id(),
      shard: "test",
      tenant_id: "t",
      owner_actor_id: "app",
      owner_actor_uid: "uid-app",
      owner_zone: "reviewer",
      activation_id: "first",
      upstream_url: "http://127.0.0.1:#{port(upstream)}",
      allow_groups: ["readers"],
      interstitial_enabled: false
    }

    {:ok, route} = RouteSync.put_route(route, opts)

    config =
      EnvoyBootstrap.yaml(
        port: 0,
        admin_port: 0,
        control_port: port(control),
        proxy_port: port(proxy)
      )

    %{listeners: %{"mesh_ingress" => url}, process: process} = launch(config, dir, client)

    %{
      opts: opts,
      sup: sup,
      control_id: control_id,
      principal: principal,
      client: client,
      route: route,
      url: url,
      process: process
    }
  end

  @doc "Starts Envoy and returns the URL of each listener by its name."
  def launch(config, dir, client, env \\ []) do
    bin = binary()
    # Envoy allocates the listener and admin ports. Read the address it
    # actually bound instead of racing a temporary free-port reservation.
    admin = Path.join(dir, "envoy.admin")

    process =
      Port.open({:spawn_executable, bin}, [
        :binary,
        :exit_status,
        :stderr_to_stdout,
        env: for({key, value} <- env, do: {String.to_charlist(key), String.to_charlist(value)}),
        args: [
          "--disable-hot-restart",
          "--concurrency",
          "1",
          "--log-level",
          "error",
          "--admin-address-path",
          admin,
          "--config-yaml",
          config
        ]
      ])

    {:os_pid, pid} = Port.info(process, :os_pid)
    on_exit(fn -> System.cmd("kill", ["-TERM", to_string(pid)], stderr_to_stdout: true) end)

    listeners =
      eventually(fn ->
        with {:ok, address} <- File.read(admin),
             true <- String.starts_with?(address, "127.0.0.1:"),
             {:ok, %{status: 200, body: data}} <-
               Finch.build(:get, "http://#{String.trim(address)}/listeners?format=json")
               |> Finch.request(client),
             %{"listener_statuses" => [_ | _] = statuses} <- Jason.decode!(data) do
          for %{"name" => name, "local_address" => %{"socket_address" => address}} <- statuses,
              into: %{},
              do: {name, "http://127.0.0.1:#{address["port_value"]}"}
        else
          _ -> nil
        end
      end)

    %{listeners: listeners, process: process, os_pid: pid}
  end

  def port(pid) do
    {:ok, {_, port}} = ThousandIsland.listener_info(pid)
    port
  end

  def eventually(fun, attempts \\ 200)
  def eventually(_, 0), do: flunk("Envoy did not become ready")

  def eventually(fun, attempts) do
    fun.() ||
      receive do
        {port, {:data, output}} when is_port(port) -> flunk(output)
        {port, {:exit_status, code}} when is_port(port) -> flunk("Envoy exited with #{code}")
      after
        20 -> eventually(fun, attempts - 1)
      end
  end

  def auth, do: [{"x-mesh-authorization", "Bearer a"}]

  def request(ctx, headers \\ auth(), path \\ "/", host \\ nil) do
    Finch.build(:get, ctx.url <> path, [{"host", host || ctx.route.hostname} | headers])
    |> Finch.request!(ctx.client)
  end

  def events(ctx) do
    ref =
      Finch.build(:get, ctx.url <> "/events", [{"host", ctx.route.hostname} | auth()])
      |> Finch.async_request(ctx.client)

    assert_receive {^ref, {:status, 200}}, 2_000
    assert_receive {^ref, {:data, "data: alive" <> _}}, 2_000
    ref
  end
end
