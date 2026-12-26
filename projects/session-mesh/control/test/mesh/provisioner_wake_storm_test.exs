defmodule Mesh.ProvisionerWakeStormTest do
  use ExUnit.Case, async: true
  alias Mesh.Adapter.ProvisionerStub
  alias Mesh.Ingress.WakeGate
  alias Mesh.{Provisioner, TestSupport}

  setup tags do
    stub = start_supervised!({ProvisionerStub, name: nil, delay_ms: 40})

    server =
      start_supervised!(
        {Provisioner,
         name: nil,
         adapter: ProvisionerStub,
         adapter_opts: [server: stub],
         wake_bulkhead_max: 1,
         cold_wake_timeout_ms: tags[:timeout_ms] || 2_000}
      )

    gate = start_supervised!({WakeGate, name: nil, max_parked_per_principal: 64})

    %{
      stub: stub,
      opts: [provisioner: server, wake_gate: gate],
      caller: TestSupport.principal("user", "client")
    }
  end

  defmodule CountingRuntime do
    def verify_caller("viewer", _), do: {:ok, Mesh.TestSupport.principal("viewer", "client")}

    def wake("t", "sandbox", activation, opts) do
      send(opts[:observer], {:wake, self(), activation})

      receive do
        :resume ->
          binding = %{actor_uid: "sandbox", activation_id: activation <> "-next"}
          {:ok, %{runtime_binding: binding}}
      after
        5_000 -> {:error, :timeout}
      end
    end

    def resolve_endpoint("t", "sandbox", opts) do
      binding = %{actor_uid: "sandbox", activation_id: opts[:activation_id]}
      {:ok, %{runtime_binding: binding, parked: false, upstream_uri: opts[:url]}}
    end
  end

  defmodule CountingUpstream do
    def init(opts), do: opts

    def call(conn, counts) do
      {:ok, body, conn} = Plug.Conn.read_body(conn)
      key = {conn.method, conn.request_path, body}
      Agent.update(counts, &Map.update(&1, key, 1, fn n -> n + 1 end))
      Plug.Conn.send_resp(conn, 200, body)
    end
  end

  test "mixed HTTP traffic shares each wake and executes each POST once through the proxy" do
    counts = start_supervised!({Agent, fn -> %{} end})

    upstream =
      start_supervised!(
        {Bandit, plug: {CountingUpstream, counts}, ip: {127, 0, 0, 1}, port: 0, startup_log: false}
      )

    {:ok, {_, port}} = ThousandIsland.listener_info(upstream)
    runtime = {CountingRuntime, [observer: self(), url: "http://127.0.0.1:#{port}"]}

    {:ok, config} =
      Mesh.Config.validate(%{wedges: %{ingress: %{enabled: true, local_dev_only: true}}})

    opts =
      Mesh.Supervisor.names(__MODULE__.HTTP) ++
        [config: config, runtime: runtime, initial_policy: TestSupport.policy(), port: 0,
         proxy_port: nil, max_parked_per_principal: 64]

    sup = start_supervised!({Mesh.Supervisor, opts})
    {_, listener, _, _} =
      Enum.find(Supervisor.which_children(sup), &match?({{Bandit, _}, _, _, _}, &1))

    {:ok, {_, control}} = ThousandIsland.listener_info(listener)
    client = __MODULE__.Client
    start_supervised!({Finch, name: client, pools: %{default: [size: 50]}})
    id = Mesh.Ingress.Hostname.mint_route_id()

    for round <- 1..2 do
      activation = "parked-#{round}"

      {:ok, route} =
        Mesh.RouteSync.put_route(
          %{
            route_id: id, shard: "a", tenant_id: "t", owner_actor_uid: "sandbox",
            owner_zone: "reviewer", activation_id: activation, parked: true,
            route_epoch: 2 * round - 1
          },
          opts
        )

      headers = [{"host", route.hostname}, {"x-mesh-authorization", "Bearer viewer"}]

      tasks =
        for i <- 1..50 do
          Task.async(fn ->
            path = "/work/#{round}/#{i}"
            {method, body} = if rem(i, 2) == 0, do: {"POST", "write-#{round}-#{i}"}, else: {"GET", ""}

            request = Finch.build(method, "http://127.0.0.1:#{control}#{path}", headers, body)
            assert %{status: 200, body: ^body} = Finch.request!(request, client)
            {method, path, body}
          end)
        end

      assert_receive {:wake, worker, ^activation}, 2_000
      wait_for_cohort(opts[:wake_gate], id, 500)
      send(worker, :resume)
      accepted = Task.await_many(tasks, 10_000)
      assert Enum.count(accepted, &(elem(&1, 0) == "POST")) == 25
      actual = Agent.get(counts, & &1)
      assert map_size(actual) == 50 * round
      for request <- accepted, do: assert(actual[request] == 1)
      refute_received {:wake, _, _}
    end
  end

  defp wait_for_cohort(_, _, 0), do: flunk("HTTP requests did not park together")
  defp wait_for_cohort(gate, id, attempts) do
    unless match?({50, _}, :sys.get_state(gate).usage[{:route, id}]) do
      Process.sleep(5)
      wait_for_cohort(gate, id, attempts - 1)
    end
  end

  test "50 parked requests share one provision per incarnation and never repeat a write", ctx do
    :ok =
      ProvisionerStub.set_actor(ctx.stub, {"t", "sandbox"}, %{
        activation_id: "act-0",
        suspended: true
      })

    runs = :counters.new(1, [])

    for n <- 1..2 do
      route = %{
        tenant_id: "t",
        owner_actor_uid: "sandbox",
        route_id: "web",
        activation_id: "act-#{n - 1}",
        parked: true
      }

      parent = self()

      tasks =
        for i <- 1..50 do
          Task.async(fn ->
            send(parent, :ready)

            receive do
              :go -> :ok
            end

            {method, headers} =
              case rem(i, 4) do
                0 -> {"GET", []}
                1 -> {"POST", [{"idempotency-key", "#{n}-#{i}"}]}
                2 -> {"POST", [{"content-type", "application/grpc"}]}
                3 -> {"GET", [{"upgrade", "websocket"}]}
              end

            wake = fn ->
              # Wait for all admissions before completing the shared wake.
              wait_for_waiters(ctx.opts[:wake_gate], 500)
              result = Provisioner.ensure_actor("t", "sandbox", "worker", ctx.opts)
              send(parent, {:binding, result})
              result
            end

            expected = "act-#{n}"
            assert {:ok, %{actor_uid: "sandbox", activation_id: ^expected}} =
                     WakeGate.handle_parked(method, headers, route, ctx.caller, wake, ctx.opts)

            case headers do
              [{"idempotency-key", key}] ->
                write = fn ->
                  :counters.add(runs, 1, 1)
                  {:ok, key}
                end

                for _ <- 1..2 do
                  assert {:ok, ^key} =
                           Provisioner.dispatch_once({"t", key}, "body", write, ctx.opts)
                end

              _ ->
                :ok
            end

            :ok
          end)
        end

      for _ <- tasks, do: assert_receive(:ready, 2_000)
      for task <- tasks, do: send(task.pid, :go)
      assert Task.await_many(tasks) == List.duplicate(:ok, 50)
      activation = "act-#{n}"

      assert_receive {:binding, {:ok, %{actor_uid: "sandbox", activation_id: ^activation}}}
      refute_received {:binding, _}

      assert ProvisionerStub.ensure_count(ctx.stub, {"t", "sandbox"}) == n
      assert :counters.get(runs, 1) == 13 * n
      if n == 1, do: assert({:ok, _} = Provisioner.suspend("t", "sandbox", activation, ctx.opts))
    end

    assert ProvisionerStub.suspend_count(ctx.stub, {"t", "sandbox"}) == 1
    assert {:error, :not_found} = Provisioner.suspend("t", "sandbox", "act-1", ctx.opts)
  end

  test "a plain POST is claimed before handoff, even if the sender then dies", ctx do
    parent = self()
    key = {"t", "post"}

    write = fn ->
      send(parent, :sent)

      receive do
        :done -> :ok
      end
    end

    {pid, ref} = spawn_monitor(fn -> Provisioner.dispatch_once(key, "one", write, ctx.opts) end)
    assert_receive :sent
    never = fn -> flunk("replayed upstream write") end
    assert {:error, :already_handed_off} = Provisioner.dispatch_once(key, "one", never, ctx.opts)
    assert {:error, :conflict} = Provisioner.dispatch_once(key, "two", never, ctx.opts)
    Process.exit(pid, :kill)
    assert_receive {:DOWN, ^ref, :process, ^pid, :killed}
    assert {:error, :already_handed_off} = Provisioner.dispatch_once(key, "one", never, ctx.opts)
  end

  test "one full bulkhead admits followers and rejects distinct tenant or actor keys", ctx do
    wake = fn -> Provisioner.ensure_actor("t", "sandbox", "worker", ctx.opts) end
    first = Task.async(wake)
    wait_until_started(ctx.stub, 100)

    assert {:error, :overloaded} =
             Provisioner.ensure_actor("other", "sandbox", "worker", ctx.opts)

    assert {:error, :overloaded} = Provisioner.ensure_actor("t", "another", "worker", ctx.opts)
    assert {:ok, binding} = wake.()
    assert {:ok, ^binding} = Task.await(first)
    assert ProvisionerStub.ensure_count(ctx.stub, {"t", "sandbox"}) == 1
    assert {:ok, _} = Provisioner.ensure_actor("other", "sandbox", "worker", ctx.opts)
  end

  @tag timeout_ms: 5
  test "timeout releases the wake slot", ctx do
    for uid <- ~w(one two) do
      assert {:error, :timeout} = Provisioner.ensure_actor("t", uid, "worker", ctx.opts)
    end
  end

  defp wait_for_waiters(_, 0), do: flunk("incomplete wake cohort")

  defp wait_for_waiters(gate, attempts) do
    unless :sys.get_state(gate).usage[{:route, "web"}] == {50, 0} do
      Process.sleep(2)
      wait_for_waiters(gate, attempts - 1)
    end
  end

  defp wait_until_started(_, 0), do: flunk("provisioner did not start")

  defp wait_until_started(stub, attempts) do
    if ProvisionerStub.ensure_count(stub, {"t", "sandbox"}) == 0 do
      Process.sleep(1)
      wait_until_started(stub, attempts - 1)
    end
  end
end
