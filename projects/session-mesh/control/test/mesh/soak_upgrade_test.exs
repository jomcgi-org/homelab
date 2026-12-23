defmodule Mesh.SoakUpgradeTest do
  use ExUnit.Case, async: false
  import Mesh.TestSupport
  alias Mesh.{Cluster, Config, RateLease, RouteSync, Session, SessionSup}
  alias Mesh.Meter.{Broker, Outbox}

  @bin System.get_env("METER_ADAPTER_BIN") || System.find_executable("meter-adapter")
  @moduletag :tmp_dir

  test "an outbox crash replaces only its broker and journal", %{tmp_dir: dir} do
    opts = Mesh.Supervisor.names(__MODULE__) ++ [config: config(nil), meter_data_dir: dir]
    start_supervised!({Mesh.Supervisor, opts})
    {:ok, owner} = SessionSup.attach(principal("client", "client"), opts)
    lease = Process.whereis(opts[:rate_lease])
    journal = Process.whereis(opts[:meter_outbox])
    broker = Process.whereis(opts[:meter_broker])
    assert is_pid(lease) and is_pid(journal) and is_pid(broker)
    children = Supervisor.which_children(opts[:opt_in_sup])
    {:meter, meter, :supervisor, _} = List.keyfind(children, :meter, 0)
    {:rate_lease, rates, :supervisor, _} = List.keyfind(children, :rate_lease, 0)
    assert rates != meter
    ref = Process.monitor(broker)
    Process.exit(journal, :kill)
    assert_receive {:DOWN, ^ref, :process, ^broker, _}, 5_000
    # A call to the supervisor waits for the restart to complete.
    assert length(Supervisor.which_children(meter)) == 2
    assert is_pid(Process.whereis(opts[:meter_broker]))
    assert Process.whereis(opts[:meter_outbox]) != journal
    assert Process.whereis(opts[:rate_lease]) == lease
    assert SessionSup.local_sessions(opts) == [owner]
  end

  if !@bin, do: @tag(skip: "requires METER_ADAPTER_BIN")

  test "three rolling application restarts preserve pending asks under load", %{tmp_dir: dir} do
    {_, 0} = System.cmd("epmd", ["-daemon"], env: [{"ERL_EPMD_ADDRESS", "127.0.0.1"}])
    {endpoint, admin} = ledger(dir)

    options = [
      config: config(endpoint),
      initial_policy: policy(),
      reply_key: {"soak", :crypto.strong_rand_bytes(32)},
      allow_insecure_dist: true
    ]

    cookie = :crypto.strong_rand_bytes(24) |> Base.url_encode64() |> String.to_charlist()
    [a, b, c] = peers = for i <- 1..3, do: peer(i, cookie, dir, options)
    for {x, y} <- [{a, b}, {b, c}, {a, c}], do: assert(remote(x, Node, :connect, [y.name]))

    client = principal("client", "client")
    reviewer = principal("reviewer", "reviewer")

    for actor <- [client, reviewer],
        do: assert({:ok, _} = remote(a, SessionSup, :attach, [actor]))

    for {source, target, live} <- [{a, b, c}, {b, c, a}, {c, a, b}] do
      {:ok, owner} = remote(source, SessionSup, :owner, [client, []])
      assert node(owner) == source.name

      assert {:ok, %{ask_id: id}} =
               remote(source, Session, :ask, [owner, client, "reviewer", "check", options])

      charge(source, id)
      assert snapshot(admin)["active_reservations"] == 1
      parent = self()
      churn = Task.async(fn -> exercise(live, client, options, parent) end)
      assert_receive :under_load, 5_000

      assert {:ok, %{handed_off: 2, failed: 0}} =
               remote(source, Cluster.Drain, :drain, [[targets: [target.name]]])

      assert {:ok, %{unresolved_attempts: []}} = remote(source, Broker, :drain, [])
      assert [] = remote(source, Outbox, :pending_attempts, [])
      restart(source)
      send(churn.pid, :stop)
      assert :ok = Task.await(churn, 10_000)

      {:ok, responder} = remote(target, SessionSup, :owner, [reviewer, []])
      {:ok, adopted} = remote(target, SessionSup, :owner, [client, []])
      assert node(adopted) == target.name

      assert {:ok, [%{msg_id: msg, reply_to: token}]} =
               remote(target, Session, :mesh_inbox, [responder])

      assert {:ok, :accepted} =
               remote(target, Session, :reply, [reviewer, token, "done", options])

      assert {:ok, :replayed} =
               remote(target, Session, :reply, [reviewer, token, "done", options])

      assert {:ok, [%{msg_id: ^id, payload: "done"}]} =
               remote(target, Session, :mesh_inbox, [adopted])

      assert {:ok, 1} = remote(target, Session, :ack, [adopted, id])
      assert {:ok, 1} = remote(target, Session, :ack, [responder, msg])
      assert snapshot(admin)["active_reservations"] == 0

      for peer <- peers do
        eventually(fn ->
          remote(peer, :ets, :info, [:mesh_route_sync, :size]) == peer.empty_size
        end)

        assert remote(peer, RouteSync, :list_routes, []) == []

        assert length(remote(peer, SessionSup, :local_sessions, [])) ==
                 if(peer == target, do: 2, else: 0)
      end
    end

    assert snapshot(admin)["usage_event_count"] == 3
  end

  defp config(endpoint) do
    {:ok, config} =
      Config.validate(%{
        http: %{enabled: false},
        extensions: %{
          room: %{enabled: true},
          rate_lease: %{enabled: true},
          meter: %{enabled: true}
        },
        adapters: %{meter: %{endpoint: endpoint}}
      })

    config
  end

  defp peer(i, cookie, dir, opts) do
    args = ~w(+S 2:2 -kernel inet_dist_use_interface {127,0,0,1})c

    {:ok, control, name} =
      :peer.start(%{
        name: :peer.random_name(~c"soak_#{i}"),
        host: ~c"localhost",
        longnames: false,
        connection: :standard_io,
        args: args ++ [~c"-setcookie", cookie]
      })

    on_exit(fn -> if Process.alive?(control), do: :peer.stop(control) end)
    peer = %{control: control, name: name}
    :ok = remote(peer, :code, :add_paths, [:code.get_path()])
    opts = opts ++ [holder_id: "pod-#{i}", meter_data_dir: Path.join(dir, "pod-#{i}")]
    :ok = remote(peer, Application, :put_env, [:session_mesh, :options, opts, [persistent: true]])
    {:ok, _} = remote(peer, Application, :ensure_all_started, [:session_mesh])
    Map.put(peer, :empty_size, remote(peer, :ets, :info, [:mesh_route_sync, :size]))
  end

  defp restart(peer) do
    root = remote(peer, Process, :whereis, [Mesh.Supervisor])
    before = tree(peer, root)
    {:group_leader, leader} = remote(peer, Process, :info, [root, :group_leader])
    table = remote(peer, :ets, :whereis, [:mesh_route_sync])
    assert is_reference(table)
    assert :ok = remote(peer, Application, :stop, [:session_mesh])
    assert remote(peer, :ets, :whereis, [:mesh_route_sync]) == :undefined

    assert %{active: 0} =
             remote(peer, DynamicSupervisor, :count_children, [GRPC.Client.Supervisor])

    survivors = remote(peer, Process, :list, [])
    assert MapSet.disjoint?(MapSet.new(before), MapSet.new(survivors))
    # Include processes started outside the supervisor tree by adapters and tasks.
    for pid <- survivors do
      refute remote(peer, Process, :info, [pid, :group_leader]) == {:group_leader, leader}
    end

    assert {:ok, _} = remote(peer, Application, :ensure_all_started, [:session_mesh])
    assert remote(peer, Outbox, :pending_attempts, []) == []
  end

  defp tree(peer, sup) do
    [
      sup
      | Enum.flat_map(remote(peer, Supervisor, :which_children, [sup]), fn
          {_, pid, :supervisor, _} when is_pid(pid) -> tree(peer, pid)
          {_, pid, _, _} when is_pid(pid) -> [pid]
          _ -> []
        end)
    ]
  end

  defp exercise(peer, client, opts, parent) do
    actor = principal("worker", "reviewer")
    {:ok, worker} = remote(peer, SessionSup, :attach, [actor])
    :ok = remote(peer, RateLease, :configure_quota, [:requests, 100_000])
    route = %{route_id: Mesh.Ingress.Hostname.mint_route_id(), tenant_id: "t", shard: "a1"}

    Enum.reduce_while(Stream.iterate(1, &(&1 + 1)), :ok, fn i, :ok ->
      holder = rem(i, 3)
      assert {:ok, _} = remote(peer, RateLease, :acquire_lease, [:requests, holder, i])

      case remote(peer, RateLease, :consume, [:requests, holder]) do
        :ok ->
          :ok

        {:error, :lease_expired} ->
          # A rolling restart between acquire and consume transfers leadership;
          # re-acquire once on the new leader and verify consumption succeeds.
          assert {:ok, _} = remote(peer, RateLease, :acquire_lease, [:requests, holder, i])
          assert :ok = remote(peer, RateLease, :consume, [:requests, holder])
      end
      assert {:ok, _} = remote(peer, RouteSync, :put_route, [Map.put(route, :route_epoch, i)])

      assert {:ok, %{msg_id: id}} =
               remote(peer, Session, :notify, [client, "worker", "ping", opts])

      assert {:ok, 1} = remote(peer, Session, :ack, [worker, id])
      if i == 1, do: send(parent, :under_load)

      receive do
        :stop -> {:halt, :ok}
      after
        1 -> {:cont, :ok}
      end
    end)

    assert :ok = remote(peer, RouteSync, :delete_route, [route.route_id])
    assert :ok = remote(peer, Session, :detach, [worker])
  end

  defp charge(peer, id) do
    spec = %{
      claims: %{
        jti: id,
        tenant_id: "t",
        subjects: [%{kind: "tenant", id: "t"}],
        session_id: "s",
        actor_uid: "actor",
        activation_id: "a",
        request_id: id,
        trace_id: id,
        limits: [%{unit_kind: "customer_credits", max_units: 100}],
        exp: System.system_time(:second) + 300
      },
      cost_basis: %{model: "mock", input_tokens_est: 1, max_output_tokens: 1},
      estimated_units: 1
    }

    assert {:ok, _} = remote(peer, Broker, :execute_call, [spec, &Map.new/0])
  end

  defp ledger(dir) do
    account = %{
      subjects: [%{kind: "tenant", id: "t"}],
      unit_kind: "customer_credits",
      balance: 10_000
    }

    path = Path.join(dir, "fixture.json")
    File.write!(path, Jason.encode!(%{accounts: [account]}))

    port =
      Port.open({:spawn_executable, @bin}, [
        :binary,
        :exit_status,
        {:line, 1024},
        args: ["--fixture", path]
      ])

    {:os_pid, pid} = Port.info(port, :os_pid)
    on_exit(fn -> System.cmd("kill", ["-TERM", to_string(pid)], stderr_to_stdout: true) end)
    assert_receive {^port, {:data, {:eol, "READY " <> endpoint}}}, 5_000
    assert_receive {^port, {:data, {:eol, "ADMIN " <> admin}}}, 5_000
    start_supervised!({Finch, name: __MODULE__.Client})
    {endpoint, "http://#{admin}/admin/reconcile"}
  end

  defp snapshot(url) do
    assert {:ok, %{status: 200, body: body}} =
             Finch.request(Finch.build(:get, url), __MODULE__.Client)

    Jason.decode!(body)
  end

  defp remote(peer, mod, fun, args), do: :peer.call(peer.control, mod, fun, args, 10_000)

  defp eventually(fun, attempts \\ 200)
  defp eventually(fun, 0), do: assert(fun.())

  defp eventually(fun, attempts) do
    unless fun.() do
      Process.sleep(10)
      eventually(fun, attempts - 1)
    end
  end
end
