defmodule Mesh.SelfParkTest do
  use ExUnit.Case, async: true
  import Mesh.TestSupport
  alias Mesh.{Adapter.Stub, Config, MCP, Metrics, Session, SessionSup}
  alias Mesh.Store.Mailbox

  defmodule Provisioner do
    def suspend(tenant, uid, activation, opts) do
      send(opts[:test], {:suspend, tenant, uid, activation, self()})

      receive do
        :finish -> {:ok, %{}}
      end
    end
  end

  defmodule Missing do
    def wake(_, _, _, _), do: {:error, :not_found}
  end

  test "WAKE-3 counts both visible and overflow messages before scheduling suspend" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__, limits: %{mailbox_max_msgs: 1})
    {:ok, pid} = SessionSup.attach(b, opts)
    {:ok, _} = Session.notify(a, "b", "one", opts)
    {:attached, data} = :sys.get_state(pid)
    extra = {%{msg_id: "two", payload: "two"}, 3}

    snapshot =
      data
      |> Map.take([:principal, :session_epoch, :topics, :pending, :consumed, :routes])
      |> Map.merge(%{state: :attached, inbox: :queue.from_list([extra])})

    assert {:ok, ^pid} = Session.adopt(pid, snapshot)

    assert {:ok, %{state: "inbox_pending", pending_count: 2}} =
             MCP.call(b, "park", %{"grace_ms" => 0}, opts)

    assert {:attached, %{suspend_at: nil}} = :sys.get_state(pid)
    assert {:error, :invalid_params} = MCP.call(b, "park", %{"grace_ms" => "zero"}, opts)
  end

  test "zone settings bound both park timers and the hourly quota" do
    {:ok, config} =
      Config.from_yaml("""
      wake_zones:
        worker:
          parked_ttl_s: 90
          grace_ms: 100
          wakes_per_hour: 2
      """)

    assert Config.wake_limits(config, "worker") == %{
             parked_ttl_s: 90,
             grace_ms: 100,
             wakes_per_hour: 2
           }

    for zone <- ~w(coder reviewer),
        do: assert(Config.wake_limits(config, zone).parked_ttl_s == 86_400)

    for zone <- ~w(orchestrator factory_orchestrator),
        do: assert(Config.wake_limits(config, zone).parked_ttl_s == 604_800)

    assert {:error, _} = Config.validate(%{wake_zones: %{"worker" => %{grace_ms: 120_001}}})
    assert {:error, _} = Config.validate(%{wake_zones: %{"worker" => %{wakes_per_hour: 0}}})
  end

  test "WAKE-3 unauthorized traffic does not cancel grace, admitted traffic does" do
    %{opts: opts, a: a, b: b, c: c} =
      mesh(__MODULE__, provisioner_adapter: {Provisioner, [test: self()]})

    {:ok, pid} = SessionSup.attach(b, opts)
    now = System.system_time(:millisecond)

    assert {:ok, %{parked_until: until}} =
             MCP.call(b, "park", %{"grace_ms" => 999_999, "parked_ttl_s" => 999_999}, opts)

    {:parked, %{suspend_at: at}} = :sys.get_state(pid)
    assert at >= now + 120_000 and until == at + 86_280_000
    assert {:error, :not_found} = Session.notify(c, "b", "no", opts)
    assert {:parked, %{suspend_at: ^at}} = :sys.get_state(pid)
    assert {:ok, _} = Session.notify(a, "b", "yes", opts)
    assert {:parked, %{suspend_at: nil}} = :sys.get_state(pid)
    assert {:ok, ^pid} = SessionSup.attach(b, opts)
    {:ok, [%{msg_id: id}]} = Session.mesh_inbox(pid)
    {:ok, 1} = Session.ack(pid, id)
    {:ok, _} = MCP.call(b, "park", %{"grace_ms" => 60}, opts)
    {:ok, _} = Session.notify(a, "b", "again", opts)
    refute_receive {:suspend, _, _, _, _}, 150
    assert Stub.wakes(opts[:stub]) == []
  end

  test "WAKE-3 ask and notify during suspend commit first and wake once after it finishes" do
    %{opts: opts, a: a, b: b} =
      mesh(__MODULE__, provisioner_adapter: {Provisioner, [test: self()]})

    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, pid} = SessionSup.attach(b, opts)
    {:ok, _} = MCP.call(b, "park", %{"grace_ms" => -1}, opts)
    assert_receive {:suspend, "t", "uid-b", "first", task}, 1_000
    assert {:ok, _} = Session.ask(owner, a, "b", "question", opts)
    assert {:ok, _} = Session.notify(a, "b", "another", opts)
    assert Stub.wakes(opts[:stub]) == []
    assert {:error, :overloaded} = SessionSup.attach(b, opts)
    send(task, :finish)
    await_wake(pid)
    assert Stub.wakes(opts[:stub]) == [{"t", "uid-b", "first"}]
    assert {:ok, [%{payload: "question"}, %{payload: "another"}]} = Session.mesh_inbox(pid)
  end

  test "WAKE-5 re-parking without a substantive reply trips the empty-wake breaker" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__)
    {:ok, pid} = SessionSup.attach(b, opts)
    {:ok, _} = SessionSup.attach(a, opts)
    :ok = Session.park(pid)

    for _ <- 1..3 do
      {:ok, %{msg_id: id}} = Session.notify(a, "b", "work", opts)
      await_wake(pid)
      {:ok, ^pid} = SessionSup.attach(b, opts)
      {:ok, 1} = Session.ack(pid, id)
      :ok = Session.park(pid)
    end

    assert {:ok, %{empty_wakes: 3}} = Session.info(pid)
    assert request(opts, "a", "notify", %{target: "b", payload: "more"}) == 429
    assert length(Stub.wakes(opts[:stub])) == 3

    assert Metrics.render(metrics_table: opts[:metrics_table]) =~
             "session_mesh_empty_wake_trips_total{} 1"

    assert {:ok, []} = Session.mesh_inbox(pid)
  end

  test "WAKE-5 a fresh activation keeps its wake quota and a reply resets the empty count" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__, limits: %{wakes_per_hour: 1})
    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, pid} = SessionSup.attach(b, opts)
    :ok = Session.park(pid)
    {:ok, _} = Session.ask(owner, a, "b", "work", opts)
    await_wake(pid)
    fresh = put_in(b.runtime_binding.activation_id, "next")
    {:ok, ^pid} = SessionSup.attach(fresh, opts)
    {:ok, [%{reply_to: token, msg_id: id}]} = Session.mesh_inbox(pid)
    {:ok, _} = MCP.call(fresh, "reply", %{"reply_token" => token, "payload" => "done"}, opts)
    {:ok, 1} = Session.ack(pid, id)
    :ok = Session.park(pid)
    assert {:ok, %{empty_wakes: 0}} = Session.info(pid)
    assert {:error, :overloaded} = Session.ask(owner, a, "b", "more", opts)
    assert {:ok, []} = Session.mesh_inbox(pid)
    assert Stub.wakes(opts[:stub]) == [{"t", "uid-b", "first"}]
  end

  test "WAKE-5 notify inherits the reply depth even when the caller omits a parent" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__, limits: %{max_message_hops: 1})
    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, peer} = SessionSup.attach(b, opts)
    {:ok, _} = Session.ask(owner, a, "b", "question", opts)
    {:ok, [%{reply_to: token}]} = Session.mesh_inbox(peer)
    {:ok, :accepted} = Session.reply(b, token, "answer", opts)
    {:ok, %{messages: [%{hop_count: 1, msg_id: id}]}} = MCP.call(a, "mesh_inbox", %{}, opts)
    {:ok, 1} = Session.ack(owner, id)
    args = %{"target" => "b", "payload" => "next"}
    assert {:error, :invalid_params} = MCP.call(a, "notify", Map.put(args, "hop_count", 0), opts)
    assert {:error, :overloaded} = MCP.call(a, "notify", args, opts)
  end

  test "WAKE-5 signed replies and post-ack follow-ups cannot exceed four hops" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__)
    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, peer} = SessionSup.attach(b, opts)

    for depth <- [0, 2, 4] do
      args = %{"target" => "b", "payload" => %{"hop_count" => 0}}
      assert {:ok, _} = MCP.call(a, "ask", args, opts)
      {:ok, [%{hop_count: ^depth, reply_to: token, msg_id: id}]} = Session.mesh_inbox(peer)
      {:ok, 1} = Session.ack(peer, id)

      if depth < 4 do
        assert {:ok, :accepted} = Session.reply(b, token, "answer", opts)
        {:ok, %{messages: [%{hop_count: reply_depth, msg_id: reply_id}]}} =
          MCP.call(a, "mesh_inbox", %{}, opts)
        assert reply_depth == depth + 1
        {:ok, 1} = Session.ack(owner, reply_id)
      else
        assert {:error, :overloaded} = Session.reply(b, token, "answer", opts)
        assert {:ok, []} = Session.mesh_inbox(owner)
      end
    end
  end

  @tag :tmp_dir
  test "WAKE-4 NotFound and TTL expiry retire the durable row", %{tmp_dir: dir} do
    config = put_in(Config.default().http.enabled, false)
    config = put_in(config.adapters.mailbox_store.backend, :disk)
    config = put_in(config.adapters.mailbox_store.data_dir, dir)

    opts =
      Mesh.Supervisor.names(__MODULE__) ++
        [
          config: config,
          initial_policy: policy(),
          reply_key: {"test", :crypto.strong_rand_bytes(32)},
          runtime: {Missing, []}
        ]

    start_supervised!({Mesh.Supervisor, opts})
    a = principal("a", "client")
    b = principal("b", "reviewer")

    for reason <- [:not_found, :expired] do
      {:ok, pid} = SessionSup.attach(b, opts)
      ref = Process.monitor(pid)

      if reason == :not_found do
        :ok = Session.park(pid)
        assert {:ok, _} = Session.notify(a, "b", "wake", opts)
      else
        {:ok, _} = MCP.call(b, "park", %{"parked_ttl_s" => 0}, opts)
      end

      assert_receive {:DOWN, ^ref, :process, ^pid, :normal}, 2_000
      assert :not_found = Mailbox.load("t", "uid-b", opts)
    end
  end

  defp await_wake(pid, tries \\ 100)
  defp await_wake(pid, 0), do: assert({:ok, %{wake: :sent}} = Session.info(pid))

  defp await_wake(pid, tries) do
    unless match?({:ok, %{wake: :sent}}, Session.info(pid)) do
      Process.sleep(10)
      await_wake(pid, tries - 1)
    end
  end
end
