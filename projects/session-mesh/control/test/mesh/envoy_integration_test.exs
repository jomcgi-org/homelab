defmodule Mesh.EnvoyFixture do
  @moduledoc false
  import ExUnit.Assertions
  import ExUnit.Callbacks
  alias Mesh.{Adapter.Stub, Config, DevIngress, RouteSync, TestSupport, XDS}
  alias Mesh.Ingress.Hostname

  def binary do
    System.get_env("ENVOY_BIN") || System.find_executable("envoy")
  end

  def setup_mesh(namespace, mode, dir) do
    bin = binary()
    {output, 0} = System.cmd(bin, ["--version"], stderr_to_stdout: true)
    assert output =~ "/1.40.2/"
    ingress = %{
      enabled: true,
      mode: mode,
      experimental_rds: mode == :rds,
      local_dev_only: mode == :rds,
      auth_host: "auth.example.net"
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

    if mode == :rds do
      :ok =
        :telemetry.attach(
          namespace,
          [:mesh, :rds, :request],
          &__MODULE__.observe/4,
          {self(), opts[:xds]}
        )

      on_exit(fn -> :telemetry.detach(namespace) end)
    end

    sup = start_supervised!({Mesh.Supervisor, opts}, id: namespace)
    client = Module.concat(namespace, Client)
    start_supervised!({Finch, name: client}, id: client)

    upstream =
      start_supervised!(
        {Bandit, plug: DevIngress.Sandbox, ip: {127, 0, 0, 1}, port: 0, startup_log: false}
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

    # Envoy allocates the listener and admin ports. Read the address it
    # actually bound instead of racing a temporary free-port reservation.
    admin = Path.join(dir, "#{mode}.admin")

    config =
      XDS.envoy_bootstrap_yaml(mode,
        config: config,
        listener_port: 0,
        admin_port: 0,
        control_port: port(control),
        proxy_port: port(proxy),
        refresh_delay_ms: 100
      )

    process =
      Port.open({:spawn_executable, bin}, [
        :binary,
        :exit_status,
        :stderr_to_stdout,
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

    url =
      eventually(fn ->
        with {:ok, address} <- File.read(admin),
             true <- String.starts_with?(address, "127.0.0.1:"),
             {:ok, %{status: 200, body: data}} <-
               Finch.build(:get, "http://#{String.trim(address)}/listeners?format=json")
               |> Finch.request(client),
             %{
               "listener_statuses" => [
                 %{"local_address" => %{"socket_address" => %{"port_value" => port}}}
               ]
             } <- Jason.decode!(data) do
          "http://127.0.0.1:#{port}"
        else
          _ -> nil
        end
      end)

    ctx = %{
      opts: opts,
      sup: sup,
      control_id: control_id,
      principal: principal,
      client: client,
      route: route,
      url: url,
      mode: mode,
      process: process
    }

    if mode == :rds, do: ack(opts)
    ctx
  end

  defp port(pid) do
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

  def observe(_, _, %{version: version, xds: xds}, {pid, xds}),
    do: send(pid, {:rds_request, version})

  def observe(_, _, _, _), do: :ok

  def ack(opts) do
    version = RouteSync.version_vector(opts) |> RouteSync.encode_version()
    assert_receive {:rds_request, ^version}, 4_000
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

defmodule Mesh.EnvoyIntegrationTest do
  use ExUnit.Case
  import Mesh.EnvoyFixture
  alias Mesh.{Adapter.Stub, RouteSync, StreamProxy}
  alias Mesh.Ingress.{Headers, Hostname, Login}

  if !Mesh.EnvoyFixture.binary(), do: @moduletag(skip: "requires Envoy 1.40.2")
  @moduletag :tmp_dir

  for mode <- [:ext_authz, :rds] do
    test "#{mode} enforces the browser and credential boundary through Envoy", %{tmp_dir: dir} do
      ctx = setup_mesh(__MODULE__, unquote(mode), dir)

      caller = [
        {"cookie", "app=ok; __Host-mesh-session=drop"},
        {"authorization", "Basic app"},
        {"x-mesh-forged", "attacker"},
        {"x-mesh-user", "forged"},
        {"x-runtime-owner", "forged"} | auth()
      ]

      assert %{status: 200, headers: response, body: body} = request(ctx, caller)
      assert %{"headers" => headers} = Jason.decode!(body)
      assert headers["cookie"] == "app=ok"
      assert headers["authorization"] == "Basic app"
      assert headers["x-mesh-user"] == Headers.pseudonymous_user(ctx.route.route_id, "t", "a")
      assert headers["x-mesh-groups"] == "readers"
      refute headers["x-mesh-authorization"]
      refute headers["x-mesh-forged"]
      refute headers["x-runtime-owner"]
      assert Headers.values(response, "set-cookie") == ["app=saved; Path=/"]
      assert {"x-robots-tag", "noindex"} in response

      {:ok, sibling} = Hostname.format_host("test", Hostname.mint_route_id(), "mesh.localhost")
      # The meter endpoints stay off the public listener, with or without a caller.
      for action <- ["charge-token", "admit", "settle"],
          path <- ["/.mesh/meter/#{action}", "/.mesh//meter/#{action}"],
          headers <- [[], auth()],
          do: assert(%{status: 404, body: ""} = request(ctx, headers, path))

      assert %{status: 401, body: denial} = request(ctx, [])
      assert %{status: 401, body: ^denial} = request(ctx, [], "/", sibling)
      {:ok, code} = Login.issue_handoff_code(ctx.principal, ctx.route.route_id, ctx.opts)
      {:ok, session} = Login.exchange_handoff_code(code, ctx.route.route_id, ctx.opts)
      cookie = {"cookie", session.cookie_name <> "=" <> session.cookie_value}

      ws = [
        cookie,
        {"connection", "upgrade"},
        {"upgrade", "websocket"},
        {"sec-websocket-version", "13"},
        {"sec-websocket-key", "dGhlIHNhbXBsZSBub25jZQ=="},
        {"origin", "https://" <> sibling}
      ]

      assert request(ctx, ws).status == 403
      echo_and_revoke(ctx, cookie)
      {:ok, _} = RouteSync.put_route(%{ctx.route | parked: true, route_epoch: 2}, ctx.opts)

      assert %{status: 200, body: prompt} =
               request(ctx, [cookie, {"sec-fetch-site", "same-site"}])

      assert prompt =~ "Click to wake"
      assert Stub.wakes(ctx.opts[:stub]) == []
    end

    test "#{mode} cuts established SSE on expiry and revocation, and fails closed without authz",
         %{tmp_dir: dir} do
      ctx = setup_mesh(__MODULE__, unquote(mode), dir)
      ref = events(ctx)
      start = System.monotonic_time(:millisecond)
      :ok = StreamProxy.expire_lease(ctx.opts[:stream_proxy])
      assert_receive {^ref, {:error, _}}, 4_900
      assert System.monotonic_time(:millisecond) - start < 5_000
      assert request(ctx).status == 503
      :ok = StreamProxy.renew_lease(ctx.opts[:stream_proxy])
      ref = events(ctx)
      start = System.monotonic_time(:millisecond)
      {:ok, _} = RouteSync.revoke_route("t", ctx.route.route_id, ctx.opts)
      assert_receive {^ref, {:error, _}}, 4_900
      assert System.monotonic_time(:millisecond) - start < 5_000
      if ctx.mode == :rds, do: ack(ctx.opts)
      assert request(ctx).status == 404

      route = Map.drop(ctx.route, [:hostname]) |> Map.put(:route_id, Hostname.mint_route_id())
      {:ok, live} = RouteSync.put_route(route, ctx.opts)
      if ctx.mode == :rds, do: ack(ctx.opts)
      assert request(ctx, auth(), "/", live.hostname).status == 200
      :ok = Supervisor.terminate_child(ctx.sup, ctx.control_id)
      assert request(ctx, auth(), "/", live.hostname).status in [403, 503]
    end
  end

  defp echo_and_revoke(ctx, {_, cookie}) do
    {:ok, socket} =
      :gen_tcp.connect({127, 0, 0, 1}, URI.parse(ctx.url).port, [
        :binary,
        active: false,
        packet: :line
      ])

    host = ctx.route.hostname
    scheme = if ctx.mode == :rds, do: "http", else: "https"

    :ok =
      :gen_tcp.send(socket, [
        "GET /ws HTTP/1.1\r\nHost: #{host}\r\nOrigin: #{scheme}://#{host}\r\nCookie: #{cookie}\r\n",
        "Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\n",
        "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n"
      ])

    assert {:ok, "HTTP/1.1 101" <> _} = :gen_tcp.recv(socket, 0, 2_000)
    read_headers(socket)
    :ok = :inet.setopts(socket, packet: :raw)
    # A masked text frame carrying "ok".
    :ok = :gen_tcp.send(socket, <<129, 130, 1, 2, 3, 4, 110, 105>>)
    assert {:ok, <<129, 2, "ok">>} = :gen_tcp.recv(socket, 4, 2_000)
    :ok = StreamProxy.expire_lease(ctx.opts[:stream_proxy])
    assert {:error, :closed} = :gen_tcp.recv(socket, 0, 2_000)
    :ok = StreamProxy.renew_lease(ctx.opts[:stream_proxy])
  end

  defp read_headers(socket) do
    case :gen_tcp.recv(socket, 0, 2_000) do
      {:ok, "\r\n"} -> :ok
      {:ok, _} -> read_headers(socket)
    end
  end
end
