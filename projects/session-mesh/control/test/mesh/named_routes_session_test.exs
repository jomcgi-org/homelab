defmodule Mesh.NamedRoutesSessionTest do
  use ExUnit.Case, async: true
  import Mesh.TestSupport, only: [policy: 0, principal: 2]
  alias Mesh.{Config, RouteSync, Session, SessionSup}

  @moduletag :tmp_dir

  defmodule BrokenMailbox do
    # Runs a hook in the middle of the save, and then fails it.
    use GenServer
    def start_link(opts), do: GenServer.start_link(__MODULE__, opts[:hook], name: opts[:name])
    @impl true
    def init(hook), do: {:ok, hook}

    @impl true
    def handle_call({_, {:save, _}}, _, hook) do
      hook.()
      {:reply, {:error, :eio}, hook}
    end

    def handle_call(_, _, hook), do: {:reply, {:error, :eio}, hook}
  end

  setup %{tmp_dir: dir} do
    ingress = %{
      enabled: true,
      local_dev_only: true,
      route_id_format: :words,
      named_routes: %{enabled: true, claim_zones: ["reviewer"]}
    }

    {:ok, config} =
      Config.validate(%{
        http: %{enabled: false},
        adapters: %{mailbox_store: %{backend: :disk, data_dir: dir}},
        wedges: %{ingress: ingress}
      })

    opts =
      Mesh.Supervisor.names(__MODULE__) ++
        [config: config, initial_policy: policy(), reply_key: {"test", :crypto.strong_rand_bytes(32)}]

    start_supervised!({Mesh.Supervisor, opts})
    {:ok, session} = SessionSup.attach(principal("b", "reviewer"), opts)
    %{opts: opts, session: session}
  end

  defp break(opts, hook \\ fn -> :ok end) do
    Process.unregister(opts[:mailbox_store])
    start_supervised!({BrokenMailbox, name: opts[:mailbox_store], hook: hook})
  end

  defp narrow, do: %{endpoint: "web", alias: "preview", allow_principals: ["someone"]}
  defp wide, do: %{endpoint: "web", alias: "preview", allow_zones: ["client"]}

  test "a failed update brings the previous audience back", %{opts: opts, session: session} do
    {:ok, _} = Session.expose(session, narrow(), opts)
    {:ok, before} = RouteSync.lookup_route("preview", opts)
    test = self()
    break(opts, fn -> send(test, {:live, RouteSync.lookup_route("preview", opts)}) end)

    assert {:error, :unavailable} = Session.expose(session, wide(), opts)
    # The wide grant was live before the save failed.
    assert_received {:live, {:ok, %{allow_zones: ["client"]} = published}}

    assert {:ok, current} = RouteSync.lookup_route("preview", opts)
    assert %{allow_principals: ["someone"], allow_zones: nil, owner_actor_uid: "uid-b"} = current
    assert current.rebind_generation == before.rebind_generation
    assert current.route_epoch == published.route_epoch + 1
  end

  test "a failed update ends the alias when the previous audience cannot return", ctx do
    {:ok, _} = Session.expose(ctx.session, narrow(), ctx.opts)

    # Another write takes the epoch that the undo needs.
    break(ctx.opts, fn ->
      {:ok, route} = RouteSync.lookup_route("preview", ctx.opts)
      {:ok, _} = RouteSync.put_named_route(%{route | route_epoch: route.route_epoch + 1}, ctx.opts)
    end)

    assert {:error, :unavailable} = Session.expose(ctx.session, wide(), ctx.opts)
    assert {:error, :revoked} = RouteSync.lookup_route("preview", ctx.opts)
  end

  test "a failed update leaves the binding of the next owner alone", ctx do
    {:ok, _} = Session.expose(ctx.session, narrow(), ctx.opts)

    break(ctx.opts, fn ->
      {:ok, route} = RouteSync.lookup_route("preview", ctx.opts)
      {:ok, _} = RouteSync.rebind_named_route(%{route | owner_actor_uid: "uid-c"}, ctx.opts)
    end)

    assert {:error, :unavailable} = Session.expose(ctx.session, wide(), ctx.opts)

    assert {:ok, %{owner_actor_uid: "uid-c", rebind_generation: 1}} =
             RouteSync.lookup_route("preview", ctx.opts)
  end

  test "a failed first claim leaves nothing live", %{opts: opts, session: session} do
    break(opts)
    assert {:error, :unavailable} = Session.expose(session, wide(), opts)
    assert {:error, :revoked} = RouteSync.lookup_route("preview", opts)
    assert RouteSync.route_retired?("preview", opts)
    assert RouteSync.list_routes(opts) == []
  end

  test "a failed mint leaves nothing live", %{opts: opts, session: session} do
    break(opts)
    assert {:error, :unavailable} = Session.expose(session, %{endpoint: "web"}, opts)
    assert RouteSync.list_routes(opts) == []
  end
end
