defmodule Mesh.DevIngress do
  @moduledoc "Loopback-only ingress quickstart. No DNS, external identity provider or runtime required."
  alias Mesh.{Adapter.Stub, CLI, Config, Principal, RouteSync, SessionSup}
  alias Mesh.Ingress.Hostname

  defmodule Sandbox do
    @moduledoc false
    import Plug.Conn
    def init(opts), do: opts

    defmodule Echo do
      @moduledoc false
      @behaviour WebSock
      def init(state), do: {:ok, state}
      def handle_in({bytes, opcode: opcode}, state), do: {:push, {opcode, bytes}, state}
      def handle_info(_, state), do: {:ok, state}
    end

    def call(%{request_path: "/ws"} = conn, _),
      do: upgrade_adapter(conn, :websocket, {Echo, nil, []})

    def call(%{request_path: "/events"} = conn, _) do
      conn |> put_resp_content_type("text/event-stream") |> send_chunked(200) |> emit()
    end

    def call(conn, _) do
      {:ok, body, conn} = read_body(conn)

      echo = %{
        headers: Map.new(conn.req_headers),
        method: conn.method,
        body: body,
        query: conn.query_string
      }

      conn
      |> prepend_resp_headers([
        {"set-cookie", "app=saved; Path=/"},
        {"set-cookie", "__Host-mesh-session=forged; Path=/; Secure"}
      ])
      |> put_resp_content_type("application/json")
      |> send_resp(200, Jason.encode!(echo))
    end

    defp emit(conn) do
      case chunk(conn, "data: alive\n\n") do
        {:ok, conn} ->
          Process.sleep(50)
          emit(conn)

        {:error, _} ->
          conn
      end
    end
  end

  def run(_opts \\ []) do
    {:ok, config} =
      Config.validate(%{
        wedges: %{
          ingress: %{enabled: true, local_dev_only: true, interstitial_enabled: false},
          coordination: %{enabled: false}
        }
      })

    opts =
      Mesh.Supervisor.names(__MODULE__) ++
        # The scenario uses the control listener only. The proxy listener has a
        # fixed port, which a mesh on the same host can already have.
        [config: config, initial_policy: policy(), port: 0, proxy_port: nil]

    children = [
      {Mesh.Supervisor, opts},
      {Bandit, plug: Sandbox, ip: {127, 0, 0, 1}, port: 0, startup_log: false},
      {Finch, name: __MODULE__.Client}
    ]

    with {:ok, sup} <- Supervisor.start_link(children, strategy: :one_for_one) do
      try do
        scenario(opts, listener_port(sup), listener_port(opts[:name]))
      after
        Supervisor.stop(sup)
      end
    end
  end

  defp listener_port(sup) do
    {_, listener, _, _} =
      Enum.find(Supervisor.which_children(sup), &match?({{Bandit, _}, _, _, _}, &1))

    {:ok, {_, port}} = ThousandIsland.listener_info(listener)
    port
  end

  defp scenario(opts, upstream, port) do
    for zone <- ~w(viewer guest admin) do
      {:ok, actor} =
        Principal.from_verified(%{
          tenant_id: "demo",
          actor_id: zone,
          zone: zone,
          expires_at: System.system_time(:second) + 300,
          runtime_binding: %{actor_uid: "uid-" <> zone, activation_id: "1", runtime_ref: "local"}
        })

      Stub.put_token(opts[:stub], zone, actor)
      if zone == "viewer", do: SessionSup.attach(actor, opts)
    end

    id = Hostname.mint_route_id()

    {:ok, route} =
      RouteSync.put_route(
        %{
          route_id: id,
          shard: "dev",
          tenant_id: "demo",
          owner_actor_id: "app",
          owner_actor_uid: "uid-app",
          owner_zone: "sandbox",
          activation_id: "1",
          upstream_url: "http://127.0.0.1:#{upstream}",
          interstitial_enabled: false
        },
        opts
      )

    Stub.put_route(opts[:stub], "demo", id, %{tenant_id: "demo", zone: route.owner_zone})

    request = fn token ->
      headers = [
        {"host", route.hostname},
        {"x-mesh-authorization", "Bearer " <> token},
        {"cookie", "app=kept"},
        {"x-mesh-forged", "drop"}
      ]

      Finch.build(:get, "http://127.0.0.1:#{port}/", headers) |> Finch.request(__MODULE__.Client)
    end

    with {:ok, %{status: 200, body: body}} <- request.("viewer"),
         {:ok, %{"headers" => %{"cookie" => "app=kept"} = headers}} <- Jason.decode(body),
         false <-
           Map.has_key?(headers, "x-mesh-authorization") or Map.has_key?(headers, "x-mesh-forged"),
         {:ok, %{status: 404}} <- request.("guest"),
         {:ok, %{decisions: %{route: :allow}, reason: reason, policy_version: version}} <-
           CLI.run(
             ~w(explain --tenant demo viewer route:#{id}),
             Keyword.put(opts, :credential, "admin")
           ),
         :ok <- revoke_stream(port, route, opts) do
      {:ok,
       %{
         authorized: 200,
         denied: 404,
         app_cookie: "kept",
         mesh_credentials: "stripped",
         sse: "revoked",
         explain: %{route: :allow, reason: reason, policy_version: version}
       }}
    else
      _ -> {:error, :scenario_failed}
    end
  end

  defp revoke_stream(port, route, opts) do
    request =
      Finch.build(:get, "http://127.0.0.1:#{port}/events", [
        {"host", route.hostname},
        {"x-mesh-authorization", "Bearer viewer"}
      ])

    ref = Finch.async_request(request, __MODULE__.Client)

    try do
      receive do
        {^ref, {:data, "data: alive" <> _}} ->
          {:ok, _} = RouteSync.revoke_route(route.tenant_id, route.route_id, opts)

          receive do
            {^ref, {:error, _}} -> :ok
            {^ref, :done} -> :ok
          after
            5_000 -> :timeout
          end
      after
        5_000 -> :timeout
      end
    after
      Finch.cancel_async_request(ref)
    end
  end

  defp policy do
    %{
      version: 1,
      tenants: %{
        "demo" => %{
          admin_zones: ["admin"],
          rules: [%{from_zone: "viewer", to_zone: "sandbox", capabilities: [:discover, :route]}]
        }
      }
    }
  end
end
