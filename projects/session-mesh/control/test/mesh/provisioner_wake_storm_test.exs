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
         wake_timeout_ms: tags[:timeout_ms] || 2_000}
      )

    gate = start_supervised!({WakeGate, name: nil, max_parked_per_principal: 64})

    %{
      stub: stub,
      opts: [provisioner: server, wake_gate: gate],
      caller: TestSupport.principal("user", "client")
    }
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
