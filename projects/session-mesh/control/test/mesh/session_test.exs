defmodule Mesh.SessionTest do
  use ExUnit.Case, async: true
  import Mesh.TestSupport
  alias Mesh.{Adapter.Stub, Session, SessionSup}

  defmodule ControlledRuntime do
    def wake(_, uid, activation, opts) do
      send(opts[:test], {:waking, uid, activation, self()})

      receive do
        {:finish, result} -> result
      end
    end
  end

  test "one in-flight wake survives a reconnect and consecutive failures exhaust the budget" do
    %{a: a, b: b, opts: opts} = wake_mesh(%{wake_failure_budget: 2})
    {:ok, pid} = SessionSup.attach(b, opts)
    :ok = Session.park(pid)
    assert {:ok, _} = Session.notify(a, "b", "one", opts)
    assert_receive {:waking, "uid-b", "first", task}
    assert {:ok, ^pid} = SessionSup.attach(b, opts)
    :ok = Session.park(pid)
    for _ <- 1..10, do: assert({:ok, _} = Session.notify(a, "b", "more", opts))
    assert {:ok, %{wake: :pending}} = Session.info(pid)
    refute_receive {:waking, _, _, _}, 50
    send(task, {:finish, {:error, :invalid_wake_response}})

    assert_eventually(fn ->
      match?({:ok, %{wake_failures: 1, wake: :idle}}, Session.info(pid))
    end)

    assert {:ok, _} = Session.notify(a, "b", "last", opts)
    assert_receive {:waking, "uid-b", "first", second}
    send(second, {:finish, {:error, :invalid_wake_response}})
    assert_eventually(fn -> match?({:ok, %{wake_failures: 2}}, Session.info(pid)) end)
    assert {:error, :overloaded} = Session.notify(a, "b", "blocked", opts)
  end

  test "a timed-out runtime opens the shared wake circuit until cooldown" do
    %{a: a, b: b, c: c, opts: opts} =
      wake_mesh(%{
        wake_timeout_ms: 100,
        wake_retry_base_ms: 350,
        wake_breaker_threshold: 1,
        wake_breaker_cooldown_ms: 200
      })

    {:ok, first} = SessionSup.attach(b, opts)
    {:ok, second} = SessionSup.attach(c, opts)
    :ok = Session.park(first)
    :ok = Session.park(second)
    assert {:ok, _} = Session.notify(a, "b", "one", opts)
    assert_receive {:waking, "uid-b", "first", _}
    assert_eventually(fn -> match?({:ok, %{wake_failures: 1}}, Session.info(first)) end)
    assert {:ok, _} = Session.notify(a, "c", "two", opts)
    assert_eventually(fn -> match?({:ok, %{wake_failures: 1}}, Session.info(second)) end)
    refute_receive {:waking, _, _, _}, 50
    assert {:ok, _} = Session.notify(a, "c", "again", opts)
    assert_receive {:waking, "uid-c", "first", task}, 1_000
    send(
      task,
      {:finish,
       {:ok,
        %{
          resumed_from: "first",
          runtime_binding: %{
            actor_uid: "uid-c",
            activation_id: "first-resumed",
            runtime_ref: "local"
          }
        }}}
    )

    assert_eventually(fn ->
      match?({:ok, %{wake: :sent, wake_failures: 0}}, Session.info(second))
    end)
  end

  defp wake_mesh(limits) do
    start_supervised!({Stub, name: Mesh.Supervisor.names(__MODULE__)[:stub]})
    mesh(__MODULE__, runtime: {ControlledRuntime, [test: self()]}, limits: limits)
  end

  test "replayed handoff preserves order, capacity and non-expired pending asks" do
    %{a: a, b: b, opts: opts} =
      mesh(__MODULE__, limits: %{mailbox_max_msgs: 1, mailbox_max_bytes: 4})

    {:ok, owner} = SessionSup.attach(b, opts)
    {:ok, %{msg_id: first}} = Session.notify(a, "b", "one", opts)
    {:ok, [msg]} = Session.mesh_inbox(owner)
    second = %{msg | msg_id: "second", payload: "four"}
    now = System.system_time(:second)

    snapshot = %{
      state: :attached,
      session_epoch: 1,
      principal: b,
      routes: %{},
      topics: [],
      inbox: :queue.from_list([{msg, 3}, {second, 4}]),
      pending: %{"expired" => now - 1, "open" => now + 60, "used" => now + 60},
      consumed: %{"used" => {"hash", System.system_time(:millisecond)}}
    }

    for _ <- 1..2, do: assert({:ok, ^owner} = SessionSup.adopt_local_handoff(snapshot, opts))
    assert {:attached, %{pending: pending, bytes: 3}} = :sys.get_state(owner)
    assert Map.keys(pending) == ["open"]
    assert {:ok, [^msg]} = Session.mesh_inbox(owner)
    assert {:error, :overloaded} = Session.notify(a, "b", "x", opts)
    assert {:ok, 1} = Session.ack(owner, first)
    assert {:ok, [^second]} = Session.mesh_inbox(owner)
    assert {:ok, %{bytes: 4}} = Session.info(owner)
    assert {:ok, 1} = Session.ack(owner, "second")
    assert {:ok, []} = Session.mesh_inbox(owner)
    assert {:ok, %{bytes: 0}} = Session.info(owner)
  end

  test "grace redirects stop after three hops and fail when the winner dies" do
    actor = principal("owner", "client")
    config = put_in(Mesh.Config.default().http.enabled, false)

    pids =
      for {namespace, epoch} <- Enum.with_index([One, Two, Three, Four, Five]) do
        opts =
          Mesh.Supervisor.names(namespace) ++
            [config: config, grace_ms: 5_000, session_epoch: epoch]

        start_supervised!({Mesh.Supervisor, opts}, id: namespace)
        {:ok, pid} = SessionSup.attach(actor, opts)
        pid
      end

    for {[old, next], epoch} <- Enum.with_index(Enum.chunk_every(pids, 2, 1, :discard), 1) do
      announcement = %{
        tenant_id: "t",
        actor_id: "owner",
        actor_uid: "uid-owner",
        activation_id: "first",
        session_epoch: epoch,
        state_rank: 2,
        node: node(),
        pid: next
      }

      :gen_statem.cast(old, {:peer_announce, next, announcement})
      assert {:ok, %{state: :superseded, forward_to: ^next}} = Session.info(old)
    end

    [first, second, _, fourth, last] = pids
    assert {:ok, []} = Session.mesh_inbox(second)
    assert {:error, :not_found} = Session.mesh_inbox(first)
    :ok = Session.detach(last)
    assert {:error, :not_found} = Session.mesh_inbox(fourth)
  end

  test "stream loss parks, stale monitors cannot park a reconnect, and terminal states leave pg" do
    %{a: a, b: b, opts: opts} = mesh(__MODULE__)
    stream = spawn(fn -> Process.sleep(:infinity) end)
    {:ok, pid} = SessionSup.attach(a, Keyword.put(opts, :stream, stream))
    assert {:ok, %{state: :attached, generation: 1}} = Session.info(pid)
    assert [^pid] = :pg.get_local_members(opts[:pg], {:actor_uid, "t", "uid-a"})
    {:attached, %{monitor: old}} = :sys.get_state(pid)
    Process.exit(stream, :kill)
    assert_eventually(fn -> match?({:ok, %{state: :parked}}, Session.info(pid)) end)
    assert {:ok, ^pid} = SessionSup.attach(a, opts)
    send(pid, {:DOWN, old, :process, stream, :normal})
    assert {:ok, %{state: :attached, generation: 2}} = Session.info(pid)
    assert :ok = Session.drain(pid)
    assert {:ok, %{state: :draining}} = Session.info(pid)
    assert [] = :pg.get_local_members(opts[:pg], {:actor, "t", "a"})
    {:ok, other} = SessionSup.attach(b, opts)
    :ok = Session.park(other)
    :ok = Session.supersede(other)
    assert {:ok, %{state: :superseded}} = Session.info(other)
    assert [] = :pg.get_local_members(opts[:pg], {:topic, "t", "role", "reviewer"})
  end

  test "a parked actor's idle deadline does not slide on inbound traffic" do
    %{a: a, b: b, opts: opts} = mesh(__MODULE__, idle_ttl_ms: 800)
    {:ok, pid} = SessionSup.attach(b, opts)
    ref = Process.monitor(pid)
    :ok = Session.park(pid)

    for _ <- 1..3 do
      Process.sleep(150)
      assert {:ok, _} = Session.notify(a, "b", "x", opts)
    end

    # A sliding timer would give the session another 800 ms after the last delivery.
    assert_receive {:DOWN, ^ref, :process, ^pid, :normal}, 600
  end

  test "parked requester retains pending asks, inbox and retry history across an activation change" do
    %{a: a, b: b, opts: opts} = mesh(__MODULE__)
    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, recipient} = SessionSup.attach(b, opts)
    {:ok, %{ask_id: ask_id}} = Session.ask(owner, a, "b", "q", opts)
    {:ok, [%{reply_to: token}]} = Session.mesh_inbox(recipient)
    :ok = Session.park(owner)
    assert {:ok, :accepted} = Session.reply(b, token, "one", opts)
    assert {:ok, %{state: :parked}} = Session.info(owner)
    assert_eventually(fn -> Stub.wakes(opts[:stub]) == [{"t", "uid-a", "first"}] end)
    restored = put_in(a.runtime_binding.activation_id, "second")
    assert {:ok, ^owner} = SessionSup.attach(restored, opts)
    assert {:ok, :replayed} = Session.reply(b, token, "one", opts)
    assert {:ok, [%{msg_id: ^ask_id, payload: "one"}]} = Session.mesh_inbox(owner)

    assert {:error, :not_found} =
             SessionSup.attach(put_in(a.runtime_binding.actor_uid, "other"), opts)
  end

  test "concurrent replies consume one ask and expire at the retry deadline" do
    %{a: a, b: b, opts: opts} = mesh(__MODULE__, retry_window_ms: 200)
    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, recipient} = SessionSup.attach(b, opts)
    {:ok, _} = Session.ask(owner, a, "b", "q", opts)
    {:ok, [%{reply_to: token}]} = Session.mesh_inbox(recipient)

    results =
      1..16
      |> Task.async_stream(fn _ -> Session.reply(b, token, "same", opts) end)
      |> Enum.frequencies()

    assert results == %{{:ok, {:ok, :accepted}} => 1, {:ok, {:ok, :replayed}} => 15}
    assert {:ok, [%{payload: "same"}]} = Session.mesh_inbox(owner)
    Process.sleep(210)
    assert {:error, :not_found} = Session.reply(b, token, "same", opts)
  end

  test "an overloaded inbox does not consume the reply token" do
    %{a: a, b: b, opts: opts} = mesh(__MODULE__, limits: %{mailbox_max_msgs: 1})
    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, recipient} = SessionSup.attach(b, opts)

    ask = fn ->
      {:ok, _} = Session.ask(owner, a, "b", "q", opts)
      {:ok, [%{reply_to: token, msg_id: id}]} = Session.mesh_inbox(recipient)
      {:ok, 1} = Session.ack(recipient, [id])
      token
    end

    assert {:ok, :accepted} = Session.reply(b, ask.(), "one", opts)
    token = ask.()
    assert {:error, :overloaded} = Session.reply(b, token, "two", opts)
    assert {:ok, [%{msg_id: id, payload: "one"}]} = Session.mesh_inbox(owner)
    assert {:ok, 1} = Session.ack(owner, [id])
    assert {:ok, :accepted} = Session.reply(b, token, "two", opts)
    assert {:ok, [%{payload: "two"}]} = Session.mesh_inbox(owner)
  end

  test "payload, byte and count limits reject before enqueue. Ack releases capacity" do
    %{opts: opts} =
      mesh(__MODULE__, limits: %{max_payload_bytes: 4, mailbox_max_bytes: 6, mailbox_max_msgs: 2})

    for token <- ~w(a b), do: assert(request(opts, token, "attach") == 200)
    notify = fn payload -> request(opts, "a", "notify", %{target: "b", payload: payload}) end
    assert notify.("12345") == 429
    assert notify.("1234") == 200
    assert notify.("123") == 429
    assert notify.("1") == 200
    assert notify.("2") == 429
    {:ok, pid} = SessionSup.lookup({:actor, "t", "b"}, opts)
    assert {:ok, %{bytes: 5}} = Session.info(pid)
    assert {:ok, [%{msg_id: id, payload: "1234"}]} = Session.mesh_inbox(pid, 1)
    assert {:ok, 1} = Session.ack(pid, [id, id])
    assert {:ok, %{bytes: 1}} = Session.info(pid)
    assert notify.("1234") == 200
  end

  test "1,100 concurrent attach attempts return 429 above the cap while healthy actors stay responsive" do
    %{opts: opts} = mesh(__MODULE__)
    assert request(opts, "a", "attach") == 200
    assert request(opts, "b", "attach") == 200

    statuses =
      1..1_100
      |> Task.async_stream(
        fn n ->
          id = "load-#{n}"
          Stub.put_token(opts[:stub], id, principal(id, "client"))
          request(opts, id, "attach")
        end,
        max_concurrency: 32,
        ordered: false,
        timeout: 15_000
      )
      |> Enum.frequencies()

    assert statuses == %{{:ok, 200} => 998, {:ok, 429} => 102}
    assert %{active: 1_000} = DynamicSupervisor.count_children(opts[:sessions])
    assert request(opts, "a", "notify", %{target: "b", payload: "healthy"}) == 200
    assert request(opts, "b", "mesh_inbox") == 200
    assert request(opts, "b", "detach") == 200
    assert request(opts, "b", "attach") == 200
  end

  defp assert_eventually(fun, attempts \\ 100)
  defp assert_eventually(fun, 0), do: assert(fun.())

  defp assert_eventually(fun, attempts) do
    unless fun.() do
      Process.sleep(5)
      assert_eventually(fun, attempts - 1)
    end
  end
end
