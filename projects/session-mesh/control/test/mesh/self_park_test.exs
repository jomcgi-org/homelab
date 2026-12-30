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
    def resolve_endpoint(_, _, _), do: {:error, :not_found}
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

    for zone <- ~w(coder reviewer orchestrator factory_orchestrator),
        do: assert(Config.wake_limits(config, zone).parked_ttl_s == 86_400)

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

  test "WAKE-3 a wait in the grace window sees an arrival and keeps the suspend" do
    %{opts: opts, a: a, b: b, c: c} =
      mesh(__MODULE__, provisioner_adapter: {Provisioner, [test: self()]})

    {:ok, pid} = SessionSup.attach(b, opts)
    {:ok, _} = MCP.call(b, "park", %{"grace_ms" => 60_000}, opts)
    {:parked, %{suspend_at: at}} = :sys.get_state(pid)

    empty = {:ok, %{messages: [], pending_count: 0}}
    assert ^empty = MCP.call(b, "mesh_inbox", %{"wait_ms" => 150}, opts)
    assert {:parked, %{suspend_at: ^at, wake: :idle}} = :sys.get_state(pid)
    assert {:error, :not_found} = MCP.call(b, "mesh_inbox", %{}, opts)
    assert {:error, :not_found} = MCP.call(c, "mesh_inbox", %{"wait_ms" => 0}, opts)
    assert {:error, :invalid_params} = MCP.call(b, "mesh_inbox", %{"wait_ms" => 10_001}, opts)

    waiter = Task.async(fn -> MCP.call(b, "mesh_inbox", %{"wait_ms" => 10_000}, opts) end)
    refute Task.yield(waiter, 200)
    {:ok, _} = Session.notify(a, "b", "in grace", opts)
    assert {:ok, {:ok, %{messages: [], pending_count: 1}}} = Task.yield(waiter, 1_000)

    {:ok, ^pid} = SessionSup.attach(b, opts)

    assert {:ok, %{messages: [%{payload: "in grace", msg_id: id}]}} =
             MCP.call(b, "mesh_inbox", %{"wait_ms" => 10_000}, opts)

    {:ok, 1} = Session.ack(pid, id)
    refute_receive {:suspend, _, _, _, _}, 50

    # The suspend runs, so an arrival now needs a wake and not an attach.
    {:ok, _} = MCP.call(b, "park", %{"grace_ms" => 0}, opts)
    assert_receive {:suspend, "t", "uid-b", "first", task}, 1_000
    assert {:error, :not_found} = MCP.call(b, "mesh_inbox", %{"wait_ms" => 0}, opts)
    send(task, :finish)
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
    %{opts: opts, a: a, b: b} = mesh(__MODULE__, limits: %{empty_wake_cooldown_ms: 300})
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
    Process.sleep(310)
    assert {:ok, _} = Session.notify(a, "b", "probe", opts)
    await_wake(pid)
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

  test "WAKE-5 notify inherits inbound message depth even when the caller omits a parent" do
    %{opts: opts, a: a, b: b} =
      mesh(__MODULE__, initial_policy: bidirectional_policy(), limits: %{max_message_hops: 1})
    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, peer} = SessionSup.attach(b, opts)
    {:ok, _} = MCP.call(a, "notify", %{"target" => "b", "payload" => "ping"}, opts)
    {:ok, %{messages: [%{hop_count: 0, msg_id: id_b}]}} = MCP.call(b, "mesh_inbox", %{}, opts)
    {:ok, 1} = Session.ack(peer, id_b)
    {:ok, _} = MCP.call(b, "notify", %{"target" => "a", "payload" => "pong"}, opts)
    {:ok, %{messages: [%{hop_count: 1, msg_id: id_a}]}} = MCP.call(a, "mesh_inbox", %{}, opts)
    {:ok, 1} = Session.ack(owner, id_a)
    args = %{"target" => "b", "payload" => "next"}
    assert {:error, :invalid_params} = MCP.call(a, "notify", Map.put(args, "hop_count", 0), opts)
    assert {:error, :overloaded} = MCP.call(a, "notify", args, opts)
  end

  test "WAKE-5 transitive ask forwarding and signed replies cannot exceed four hops" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__, initial_policy: bidirectional_policy())
    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, peer} = SessionSup.attach(b, opts)

    # Bounce notify/ask across a and b so each hop is an inbound peer request.
    assert {:ok, _} = MCP.call(a, "notify", %{"target" => "b", "payload" => "h0"}, opts)

    for {sender, sender_pid, receiver, receiver_pid, expected} <- [
          {b, peer, a, owner, 0},
          {a, owner, b, peer, 1},
          {b, peer, a, owner, 2},
          {a, owner, b, peer, 3}
        ] do
      {:ok, %{messages: [%{hop_count: ^expected, msg_id: id}]}} =
        MCP.call(sender, "mesh_inbox", %{}, opts)

      {:ok, 1} = Session.ack(sender_pid, id)
      action = if expected == 3, do: "ask", else: "notify"

      assert {:ok, _} =
               MCP.call(
                 sender,
                 action,
                 %{"target" => receiver.actor_id, "payload" => %{"hop_count" => 0}},
                 opts
               )

      assert {:ok, _} = Session.info(receiver_pid)
    end

    {:ok, %{messages: [%{hop_count: 4, reply_to: token, msg_id: id}]}} =
      MCP.call(b, "mesh_inbox", %{}, opts)

    {:ok, 1} = Session.ack(peer, id)
    assert {:error, :overloaded} = MCP.call(b, "reply", %{"reply_token" => token, "payload" => "late"}, opts)
    assert {:ok, []} = Session.mesh_inbox(owner)
  end

  test "WAKE-5 unrelated ask/reply rounds on a long-lived actor do not accumulate hop depth" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__, initial_policy: bidirectional_policy())
    c = principal("c", "reviewer")
    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, peer_b} = SessionSup.attach(b, opts)
    {:ok, peer_c} = SessionSup.attach(c, opts)

    for {target, target_p, target_pid, round} <- [
          {"b", b, peer_b, 1},
          {"c", c, peer_c, 2},
          {"b", b, peer_b, 3},
          {"c", c, peer_c, 4},
          {"b", b, peer_b, 5}
        ] do
      assert {:ok, _} = MCP.call(a, "ask", %{"target" => target, "payload" => "q#{round}"}, opts)

      {:ok, %{messages: [%{hop_count: 0, reply_to: token, msg_id: ask_id}]}} =
        MCP.call(target_p, "mesh_inbox", %{}, opts)

      assert {:ok, %{status: :accepted}} =
               MCP.call(target_p, "reply", %{"reply_token" => token, "payload" => "a#{round}"}, opts)

      {:ok, 1} = Session.ack(target_pid, ask_id)

      {:ok, %{messages: [%{hop_count: 1, msg_id: reply_id}]}} =
        MCP.call(a, "mesh_inbox", %{}, opts)

      {:ok, 1} = Session.ack(owner, reply_id)
    end

    # After replying to inbound asks, a long-lived peer can also initiate a fresh ask at hop 0.
    assert {:ok, _} = MCP.call(b, "ask", %{"target" => "a", "payload" => "fresh"}, opts)
    assert {:ok, [%{hop_count: 0}]} = Session.mesh_inbox(owner)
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
      eventually(fn -> :pg.get_members(opts[:pg], {:actor, "t", "b"}) == [] end)
      assert :not_found = Mailbox.load("t", "uid-b", opts)
    end
  end

  @tag :tmp_dir
  test "implicit idle timeout stops the session without deleting its durable inbox", %{
    tmp_dir: dir
  } do
    config = put_in(Config.default().http.enabled, false)
    config = put_in(config.adapters.mailbox_store.backend, :disk)
    config = put_in(config.adapters.mailbox_store.data_dir, dir)

    opts =
      Mesh.Supervisor.names(__MODULE__) ++
        [
          config: config,
          initial_policy: policy(),
          reply_key: {"test", :crypto.strong_rand_bytes(32)},
          idle_ttl_ms: 40
        ]

    start_supervised!({Mesh.Supervisor, opts})
    a = principal("a", "client")
    b = principal("b", "reviewer")
    {:ok, pid} = SessionSup.attach(b, opts)
    ref = Process.monitor(pid)
    assert {:ok, _} = Session.notify(a, "b", "keep-me", opts)
    :ok = Session.park(pid)
    assert_receive {:DOWN, ^ref, :process, ^pid, :normal}, 2_000

    assert {:ok, _} = Mailbox.load("t", "uid-b", opts)
    {:ok, reattached} = SessionSup.attach(b, opts)
    assert {:ok, [%{payload: "keep-me"}]} = Session.mesh_inbox(reattached)
  end

  test "accepted notifications and asks count as work across repeated wakes" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__, initial_policy: bidirectional_policy())
    {:ok, _} = SessionSup.attach(a, opts)
    {:ok, pid} = SessionSup.attach(b, opts)
    :ok = Session.park(pid)

    for action <- ~w(notify notify notify ask ask ask) do
      assert {:ok, %{msg_id: id}} = Session.notify(a, "b", "work", opts)
      await_wake(pid)
      {:ok, ^pid} = SessionSup.attach(b, opts)
      assert {:ok, _} = MCP.call(b, action, %{"target" => "a", "payload" => "done"}, opts)
      {:ok, 1} = Session.ack(pid, id)
      :ok = Session.park(pid)
      assert {:ok, %{empty_wakes: 0}} = Session.info(pid)
    end
  end

  test "parked recipient visibility survives expiry and old delivery tuples default to hop zero" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__, initial_policy: bidirectional_policy())
    {:ok, pid} = SessionSup.attach(b, opts)
    {:ok, _} = MCP.call(b, "park", %{}, opts)

    :sys.replace_state(pid, fn {:parked, data} ->
      {:parked, put_in(data.principal.expires_at, DateTime.add(DateTime.utc_now(), -1))}
    end)

    old = {:deliver, a, :notify, "old pod", nil, nil, nil}
    assert {:ok, _} = :gen_statem.call(pid, {:unary, 1, old})
    assert {:ok, [%{from: "a", hop_count: 0}]} = Session.mesh_inbox(pid)
  end

  test "HTTP lease expiry retains depth until explicit park or the inbound age limit" do
    %{opts: opts, a: a, b: b} =
      mesh(__MODULE__, initial_policy: bidirectional_policy(), limits: %{followup_hop_ttl_ms: 500})

    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, pid} = SessionSup.attach(b, Keyword.put(opts, :http_lease_ms, 60))
    {:ok, %{msg_id: id}} = Session.notify(a, "b", "ping", opts)
    {:ok, _} = MCP.call(b, "mesh_inbox", %{}, opts)
    {:ok, 1} = Session.ack(pid, id)
    eventually(fn -> match?({:ok, %{state: :parked}}, Session.info(pid)) end)
    {:ok, ^pid} = SessionSup.attach(b, opts)
    args = %{"target" => "a", "payload" => "pong"}
    {:ok, _} = MCP.call(b, "notify", args, opts)
    {:ok, _} = MCP.call(b, "park", %{}, opts)
    {:ok, ^pid} = SessionSup.attach(b, opts)
    {:ok, _} = MCP.call(b, "notify", args, opts)
    {:ok, _} = Session.notify(a, "b", "stale", opts)
    {:ok, _} = MCP.call(b, "mesh_inbox", %{}, opts)
    Process.sleep(510)
    {:ok, _} = MCP.call(b, "mesh_inbox", %{}, opts)
    {:ok, _} = MCP.call(b, "notify", args, opts)
    assert {:ok, [%{hop_count: 1}, %{hop_count: 0}, %{hop_count: 0}]} = Session.mesh_inbox(owner)
  end

  defmodule Controlled do
    def wake("t", "uid-b", activation, opts), do: call(opts, {:wake, activation})
    def resolve_endpoint("t", "uid-b", opts), do: call(opts, {:resolve, opts[:activation_id]})

    defp call(opts, request) do
      send(opts[:test], {request, self()})

      receive do
        {:result, result} -> result
      end
    end
  end

  defp durable(dir, limits) do
    config = put_in(Config.default().http.enabled, false)
    config = put_in(config.adapters.mailbox_store.backend, :disk)
    config = put_in(config.adapters.mailbox_store.data_dir, dir)
    config = update_in(config.limits, &Map.merge(&1, limits))

    opts =
      Mesh.Supervisor.names(__MODULE__) ++
        [
          config: config,
          initial_policy: policy(),
          reply_key: {"test", :crypto.strong_rand_bytes(32)},
          provisioner_adapter: {Provisioner, [test: self()]},
          runtime: {Controlled, [test: self()]}
        ]

    start_supervised!({Mesh.Supervisor, opts})
    a = principal("a", "client")
    b = principal("b", "reviewer")
    {:ok, pid} = SessionSup.attach(b, opts)
    {pid, a, b, opts}
  end

  defp answer(request, result) do
    assert_receive {^request, task}, 2_000
    send(task, {:result, result})
  end

  defp suspend_actor(pid, b, opts) do
    {:ok, %{state: "parked"}} = MCP.call(b, "park", %{"grace_ms" => 0}, opts)
    assert_receive {:suspend, _, _, _, task}, 1_000
    send(task, :finish)
    eventually(fn -> match?({:parked, %{suspend_at: nil}}, :sys.get_state(pid)) end)
  end

  @tag :tmp_dir
  test "default limits recover from a five second outage with one reservation", %{tmp_dir: dir} do
    {pid, a, b, opts} = durable(dir, %{})
    suspend_actor(pid, b, opts)
    started = System.monotonic_time(:millisecond)
    {:ok, _} = Session.notify(a, "b", "keep", opts)

    for timeout <- [1_000, 2_000, 3_000] do
      assert_receive {{:wake, "first"}, task}, timeout
      send(task, {:result, {:error, :unavailable}})
    end

    eventually(fn -> match?({:ok, %{wake_failures: 3}}, Session.info(pid)) end)
    assert {:ok, _} = Session.notify(a, "b", "more", opts)
    elapsed = System.monotonic_time(:millisecond) - started
    refute_receive {{:wake, _}, _}, max(0, 5_000 - elapsed)
    assert_receive {{:wake, "first"}, task}, 25_000
    send(task, {:result, {:ok, %{runtime_binding: b.runtime_binding}}})
    await_wake(pid)
    assert System.monotonic_time(:millisecond) - started < 30_000
    assert {:parked, %{wake: :sent, wake_failures: 0, retry_at: nil, wake_history: [_]}} =
             :sys.get_state(pid)
  end

  @tag :tmp_dir
  test "transient retries keep their reservation across restart until a successful wake", %{tmp_dir: dir} do
    {pid, a, b, opts} =
      durable(dir, %{
        wakes_per_hour: 2,
        wake_retry_base_ms: 50,
        wake_retry_max_ms: 100,
        wake_attach_timeout_ms: 150
      })

    suspend_actor(pid, b, opts)
    {:ok, _} = Session.notify(a, "b", "keep", opts)

    for reason <- [:unavailable, :timeout, :circuit_open, :overloaded] do
      answer({:wake, "first"}, {:error, reason})
    end

    eventually(fn -> match?({:ok, %{wake_failures: 4}}, Session.info(pid)) end)
    :ok = :gen_statem.stop(pid)
    pid = rehydrate(pid, opts)
    answer({:wake, "first"}, {:ok, %{runtime_binding: b.runtime_binding}})
    await_wake(pid)
    assert {:parked, %{wake_history: [_]}} = :sys.get_state(pid)
    answer({:wake, "first"}, {:ok, %{runtime_binding: b.runtime_binding}})
    await_wake(pid)
    assert {:parked, %{wake_history: [_, _]}} = :sys.get_state(pid)
  end

  test "a grace arrival wakes the actor if the resident harness never attaches" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__, limits: %{wake_attach_timeout_ms: 200})
    {:ok, pid} = SessionSup.attach(b, opts)
    {:ok, %{state: "parked"}} = MCP.call(b, "park", %{"grace_ms" => 500}, opts)
    {:ok, _} = Session.notify(a, "b", "in grace", opts)
    assert {:parked, %{wake: :awake, suspend_at: nil, attach_until: deadline}} = :sys.get_state(pid)
    assert is_integer(deadline)
    assert Stub.wakes(opts[:stub]) == []
    await_wake(pid)
    assert [_] = Stub.wakes(opts[:stub])
    {:ok, ^pid} = SessionSup.attach(b, opts)
    assert {:ok, [%{payload: "in grace"}]} = Session.mesh_inbox(pid)
  end

  @tag :tmp_dir
  test "three invalid responses retry a durable inbox after cooldown without another delivery", %{
    tmp_dir: dir
  } do
    {pid, a, b, opts} =
      durable(dir, %{wake_retry_base_ms: 20, wake_retry_max_ms: 30, wake_failure_cooldown_ms: 400})

    {:ok, _} = MCP.call(b, "park", %{"grace_ms" => 0}, opts)
    assert_receive {:suspend, _, _, _, task}, 1_000
    {:ok, _} = Session.notify(a, "b", "keep", opts)
    send(task, :finish)
    for _ <- 1..3, do: answer({:wake, "first"}, {:error, :invalid_wake_response})
    eventually(fn -> match?({:ok, %{wake_failures: 3}}, Session.info(pid)) end)
    assert {:error, :overloaded} = Session.notify(a, "b", "blocked", opts)
    :ok = :gen_statem.stop(pid)
    pid = rehydrate(pid, opts)
    refute_receive {{:wake, _}, _}, 50
    answer({:wake, "first"}, {:ok, %{runtime_binding: b.runtime_binding}})
    await_wake(pid)
    assert {:ok, _} = Session.notify(a, "b", "after", opts)
    assert {:ok, [%{payload: "keep"}, %{payload: "after"}]} = Session.mesh_inbox(pid)
  end

  @tag :tmp_dir
  test "missing activation resolves without a fence, keeps the row on outage and adopts a replacement",
       %{tmp_dir: dir} do
    {pid, a, b, opts} = durable(dir, %{wake_retry_base_ms: 40})
    :ok = Session.park(pid)
    {:ok, _} = Session.notify(a, "b", "keep", opts)
    answer({:wake, "first"}, {:error, :not_found})
    answer({:resolve, nil}, {:error, :unavailable})
    answer({:wake, "first"}, {:error, :not_found})
    assert {:ok, _} = Mailbox.load("t", "uid-b", opts)
    binding = %{b.runtime_binding | activation_id: "next"}
    answer({:resolve, nil}, {:ok, %{runtime_binding: binding}})
    answer({:wake, "next"}, {:ok, %{runtime_binding: binding}})
    await_wake(pid)
    assert {:ok, %{principal: %{runtime_binding: ^binding}}} = Session.info(pid)
  end

  @tag :tmp_dir
  test "a missing endpoint during suspend is retried and a lost attach triggers another wake", %{
    tmp_dir: dir
  } do
    {pid, a, b, opts} = durable(dir, %{wake_retry_base_ms: 20, wake_attach_timeout_ms: 150})
    {:ok, _} = MCP.call(b, "park", %{"grace_ms" => 0}, opts)
    assert_receive {:suspend, _, _, _, task}, 1_000
    {:ok, _} = Session.notify(a, "b", "keep", opts)
    send(task, :finish)
    answer({:wake, "first"}, {:error, :not_found})
    answer({:resolve, nil}, {:error, :not_found})
    answer({:wake, "first"}, {:ok, %{runtime_binding: b.runtime_binding}})
    await_wake(pid)
    answer({:wake, "first"}, {:ok, %{runtime_binding: b.runtime_binding}})
    {:ok, ^pid} = SessionSup.attach(b, opts)
    assert {:ok, [%{payload: "keep"}]} = Session.mesh_inbox(pid)
    refute_receive {{:wake, _}, _}, 200
  end

  @tag :tmp_dir
  test "rollback reads the old inbox while the new reader restores private metadata", %{
    tmp_dir: dir
  } do
    {pid, a, b, opts} = durable(dir, %{})
    {:ok, _} = MCP.call(b, "park", %{}, opts)
    {:ok, _} = Session.notify(a, "b", "keep", opts)

    [path] =
      Path.wildcard(Path.join(dir, "mailboxes/*")) |> Enum.reject(&String.ends_with?(&1, ".lock"))

    raw = :erlang.binary_to_term(File.read!(path), [:safe])

    legacy =
      ~w(session_epoch revision journal_id pending consumed used_until routes transfers acked_ids inbox)a

    assert Map.drop(raw, legacy) |> Map.keys() == ["rfc2_meta"]
    assert [{old, _}] = :queue.to_list(raw.inbox)
    refute Map.has_key?(old, :hop_count)
    refute Map.has_key?(old, :_reply)
    assert {:ok, %{state: :parked, principal: ^b, inbox: inbox}} = Mailbox.load("t", "uid-b", opts)
    assert [{%{hop_count: 0}, _}] = :queue.to_list(inbox)
    assert {:ok, [message]} = Session.mesh_inbox(pid)
    assert Map.delete(message, :hop_count) == old
  end

  defp rehydrate(old_pid, opts) do
    eventually(fn ->
      case :pg.get_members(opts[:pg], {:actor, "t", "b"}) do
        [new_pid] when new_pid != old_pid ->
          true

        [] ->
          case Mailbox.load("t", "uid-b", opts) do
            {:ok, saved} ->
              case SessionSup.hydrate(saved, opts) do
                {:ok, _} -> true
                _ -> false
              end

            _ ->
              false
          end

        _ ->
          false
      end
    end)

    [new_pid] = :pg.get_members(opts[:pg], {:actor, "t", "b"})
    new_pid
  end

  defp eventually(fun, attempts \\ 200)
  defp eventually(fun, 0), do: assert(fun.())

  defp eventually(fun, attempts) do
    unless fun.() do
      Process.sleep(5)
      eventually(fun, attempts - 1)
    end
  end

  defp bidirectional_policy do
    base = policy()
    rules = base.tenants["t"].rules

    put_in(base.tenants["t"].rules, [
      %{
        from_zone: "reviewer",
        to_zone: "client",
        capabilities: [:discover, :notify, :ask]
      }
      | rules
    ])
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
