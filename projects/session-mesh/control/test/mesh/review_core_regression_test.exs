defmodule Mesh.ReviewCoreRegressionTest do
  use ExUnit.Case, async: false
  import Mesh.TestSupport
  alias Mesh.{Audit, CLI, Cluster, Keys, MCP, RouteSync, Runtime, Session, SessionSup}
  alias Mesh.Ingress.Login

  defmodule FailingRuntime do
    def wake(_, _, _, _), do: {:error, :unavailable}
    def verify_caller(_, opts), do: {:ok, opts[:principal]}
  end

  test "VerifyCaller protects the caller credential without a service token" do
    opts = [auth_token: "", tls_ca_file: nil, endpoint: "runtime.mesh:443"]
    assert {:error, :tls_required} = Mesh.Adapter.GRPC.verify_caller("secret", opts)

    for channel <- [
          %{host: "runtime.mesh", cred: nil},
          %{host: "localhost", cred: nil},
          %{scheme: "http", cred: %{ssl: [verify: :verify_peer, cacertfile: "ca.pem"]}},
          %{scheme: "https", cred: %{ssl: [verify: :verify_none, cacertfile: "ca.pem"]}}
        ] do
      # A CA for new connections cannot secure an existing channel.
      reused = [channel: channel, endpoint: "localhost:80", tls_ca_file: "ca.pem", auth_token: ""]
      assert {:error, :tls_required} = Mesh.Adapter.GRPC.verify_caller_with_epoch("secret", reused)
    end
  end

  test "the default HTTP attachment parks and wakes within a 30-second credential" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__)
    actor = %{b | expires_at: DateTime.add(DateTime.utc_now(), 30)}
    Mesh.Adapter.Stub.put_token(opts[:stub], "short", actor)
    assert 200 = request(opts, "short", "attach")
    assert {:ok, pid} = SessionSup.owner(actor, opts)
    assert {:attached, %{http_lease_ms: 10_000, http_deadline: deadline}} = :sys.get_state(pid)
    assert deadline < DateTime.to_unix(actor.expires_at, :millisecond)

    Process.sleep(max(0, deadline - System.system_time(:millisecond)))
    wait_wake(pid, :idle, 0, 100)
    assert {:ok, %{state: :parked}} = Session.info(pid)
    refute Mesh.Principal.expired?(actor)
    assert {:ok, _} = Session.notify(a, "b", "wake", opts)
    wait_wake(pid, :sent, 0, 100)
  end

  test "rolling credentials refresh metadata but cannot change the live identity" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__)
    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, _} = SessionSup.attach(b, opts)
    fresh = %{a | expires_at: DateTime.add(a.expires_at, 60), groups: ["writers"]}
    assert {:ok, ^owner} = SessionSup.owner(fresh, opts)
    assert {:ok, %{principal: ^fresh}} = Session.info(owner)
    renewed = %{fresh | expires_at: DateTime.add(fresh.expires_at, 60)}
    assert {:ok, _} = Session.ask(owner, renewed, "b", "question", opts)
    assert {:ok, %{principal: ^renewed}} = Session.info(owner)

    for invalid <- [
          %{renewed | expires_at: DateTime.utc_now()},
          %{renewed | zone: "admin"},
          put_in(renewed.runtime_binding.activation_id, "other"),
          put_in(renewed.runtime_binding.actor_uid, "different")
        ] do
      assert {:error, :not_found} = SessionSup.owner(invalid, opts)
      assert {:error, :not_found} = Session.ask(owner, invalid, "b", "blocked", opts)
    end
  end

  test "only an absent verified epoch permits a client counter" do
    %{opts: opts, a: a} = mesh(__MODULE__)
    assert {:ok, ^a, nil} =
             Runtime.verify_caller_with_epoch("token", runtime: {FailingRuntime, [principal: a]})

    for epoch <- [0, 5] do
      assert {:error, :invalid_params} =
               MCP.call(a, "attach", %{"session_epoch" => 6}, [session_epoch: epoch] ++ opts)
    end

    assert {:ok, _} = MCP.call(a, "attach", %{"session_epoch" => 6}, [session_epoch: nil] ++ opts)
    assert {:ok, pid} = SessionSup.owner(a, opts)
    assert {:ok, %{session_epoch: 6}} = Session.info(pid)
    assert {:error, :stale_epoch} = SessionSup.attach(a, [session_epoch: 5] ++ opts)
  end

  test "a dead winner cannot discard a superseded owner's mailbox" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__)
    {:ok, owner} = SessionSup.attach(b, opts)
    {:ok, _} = Session.notify(a, "b", "kept", opts)
    parent = self()

    winner =
      spawn(fn ->
        receive do
          {:"$gen_call", _, {:adopt, snapshot}} -> send(parent, {:adopting, snapshot})
        end

        receive do
          :fail -> exit(:normal)
        end
      end)

    announcement = %{
      tenant_id: "t", actor_id: "b", actor_uid: "uid-b", activation_id: "first",
      session_epoch: 2, state_rank: 2, node: node(), pid: winner
    }

    :gen_statem.cast(owner, {:peer_announce, winner, announcement})
    assert_receive {:adopting, %{source_incarnation: source, transfer_seq: 1}}, 1_000
    assert is_binary(source)
    assert [^owner] = :pg.get_members(opts[:pg], {:actor, "t", "b"})
    send(winner, :fail)
    assert {:ok, [%{payload: "kept"}]} = Session.mesh_inbox(owner)
    assert {:ok, ^owner} = SessionSup.owner(b, opts)
  end

  test "disconnect after adoption preserves the transfer ID and the winner's acknowledgements" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__)
    other = Mesh.Supervisor.names(__MODULE__.Winner) ++ [config: opts[:config], initial_policy: policy()]
    start_supervised!({Mesh.Supervisor, other}, id: :winner)
    {:ok, source} = SessionSup.attach(b, opts)
    {:ok, winner} = SessionSup.attach(b, other)
    {:ok, %{msg_id: id}} = Session.notify(a, "b", "once", opts)
    {:attached, %{source_incarnation: incarnation}} = :sys.get_state(source)
    parent = self()

    for attempt <- [:disconnect, :retry] do
      proxy =
        spawn(fn ->
          receive do
            {:"$gen_call", from, {:adopt, snapshot}} ->
              result = Session.adopt(winner, snapshot)
              send(parent, {:adopted, self(), result, snapshot})

              receive do
                :disconnect -> exit(:noconnection)
                :retry -> :gen_statem.reply(from, result)
              end
          end
        end)

      announce_winner(source, proxy)
      assert_receive {:adopted, ^proxy, {:ok, ^winner}, snapshot}, 1_000
      assert {snapshot.source_incarnation, snapshot.transfer_seq} == {incarnation, 1}
      assert {:handoff, :attached, :election, _} = elem(:sys.get_state(source), 0)

      if attempt == :disconnect do
        assert {:ok, 1} = Session.ack(winner, id)
      else
        # A separate divergent transfer can also carry the old message.
        stale = %{snapshot | source_incarnation: "another-owner"}
        assert {:ok, ^winner} = Session.adopt(winner, stale)
        assert {:ok, []} = Session.mesh_inbox(winner)
      end

      send(proxy, attempt)
      assert {:ok, info} = Session.info(source)
      assert info.state == if(attempt == :disconnect, do: :attached, else: :superseded)
    end

    assert {:ok, []} = Session.mesh_inbox(source)
  end

  defp announce_winner(source, pid) do
    announcement = %{
      tenant_id: "t", actor_id: "b", actor_uid: "uid-b", activation_id: "first",
      session_epoch: 2, state_rank: 2, node: node(), pid: pid
    }

    :gen_statem.cast(source, {:peer_announce, pid, announcement})
  end

  test "older transfers cannot replay acknowledgements or reopen a consumed ask" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__, retry_window_ms: 10)
    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, recipient} = SessionSup.attach(b, opts)
    {:ok, %{ask_id: id}} = Session.ask(owner, a, "b", "question", opts)
    {:ok, [%{reply_to: token}]} = Session.mesh_inbox(recipient)
    {:attached, before_reply} = :sys.get_state(owner)
    assert {:ok, :accepted} = Session.reply(b, token, "answer", opts)
    {:attached, after_reply} = :sys.get_state(owner)
    snapshot = snapshot(after_reply, 2)
    assert {:ok, ^owner} = Session.adopt(owner, snapshot)
    assert {:ok, 1} = Session.ack(owner, id)
    for seq <- [1, 2], do: assert({:ok, ^owner} = Session.adopt(owner, %{snapshot | transfer_seq: seq}))
    assert {:ok, []} = Session.mesh_inbox(owner)
    Process.sleep(20)
    assert {:error, :not_found} = Session.reply(b, token, "answer", opts)
    # A different owner can also carry a stale copy of the pending ask.
    stale = Map.put(snapshot(before_reply, 1), :source_incarnation, "other")
    assert {:ok, ^owner} = Session.adopt(owner, stale)
    assert {:error, :not_found} = Session.reply(b, token, "answer", opts)
    assert {:ok, []} = Session.mesh_inbox(owner)
  end

  test "a parked handoff preserves the idle deadline and failed wake count" do
    %{opts: opts, b: b} = mesh(__MODULE__, idle_ttl_ms: 10_000)
    {:ok, owner} = SessionSup.attach(b, opts)
    :ok = Session.park(owner)
    {:parked, data} = :sys.get_state(owner)
    deadline = System.system_time(:millisecond) + 300
    snapshot = Map.merge(snapshot(data, 1), %{state: :parked, idle_deadline: deadline, wake_failures: 2})
    ref = Process.monitor(owner)
    assert {:ok, ^owner} = Session.adopt(owner, snapshot)
    assert {:parked, %{idle_deadline: ^deadline, wake_failures: 2}} = :sys.get_state(owner)
    assert_receive {:DOWN, ^ref, :process, ^owner, :normal}, 1_000
  end

  defmodule WakeRuntime do
    def wake(_, uid, activation, opts) do
      send(opts[:test], {:wake_attempt, uid, activation, self()})

      receive do
        {:finish, response} -> response
      end
    end
  end

  test "an older parked owner's sent wake cannot cancel the winner's pending attempt" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__)
    other =
      Mesh.Supervisor.names(__MODULE__.Winner) ++
        [config: opts[:config], initial_policy: policy(), runtime: {WakeRuntime, [test: self()]}]

    start_supervised!({Mesh.Supervisor, other}, id: :winner)
    {:ok, source} = SessionSup.attach(b, [session_epoch: 1] ++ opts)
    {:ok, winner} = SessionSup.attach(b, [session_epoch: 2] ++ other)
    :ok = Session.park(source)
    :ok = Session.park(winner)
    assert {:ok, _} = Session.notify(a, "b", "old", opts)
    wait_wake(source, :sent, 0, 100)
    assert {:ok, _} = Session.notify(a, "b", "new", other)
    assert_receive {:wake_attempt, "uid-b", "first", task}, 1_000
    assert {:parked, %{wake: :pending, wake_ref: ref}} = :sys.get_state(winner)
    assert is_reference(ref)

    sent = capture_handoff(source)
    assert %{wake: :sent, session_epoch: 1, wake_target: {"t", "uid-b", "first"}} = sent
    assert {:ok, ^winner} = Session.adopt(winner, sent)
    assert {:parked, %{session_epoch: 2, wake: :pending, wake_ref: ^ref}} = :sys.get_state(winner)
    send(task, {:finish, {:error, :unavailable}})
    wait_wake(winner, :idle, 1, 100)
  end

  test "a pending handoff rejoins the wake and a sent handoff suppresses duplicate wakes" do
    names = Mesh.Supervisor.names(__MODULE__)
    start_supervised!({Mesh.Adapter.Stub, name: names[:stub]})
    %{opts: opts, a: a, b: b} = mesh(__MODULE__, runtime: {WakeRuntime, [test: self()]})
    {:ok, pid} = SessionSup.attach(b, opts)
    :ok = Session.park(pid)
    assert {:ok, _} = Session.notify(a, "b", "first", opts)
    assert_receive {:wake_attempt, "uid-b", "first", task}, 1_000
    pending = capture_handoff(pid)
    assert %{wake: :pending, wake_target: {"t", "uid-b", "first"}} = pending
    :ok = Session.detach(pid)
    assert {:ok, next} = SessionSup.adopt_local_handoff(pending, opts)
    assert {:ok, %{wake: :pending}} = Session.info(next)
    assert {:ok, ^next} = Session.adopt(next, pending)
    send(task, {:finish, {:ok, %{runtime_binding: b.runtime_binding}}})
    wait_wake(next, :sent, 0, 100)

    sent = capture_handoff(next)
    assert %{wake: :sent, wake_target: {"t", "uid-b", "first"}} = sent
    :ok = Session.detach(next)
    assert {:ok, final} = SessionSup.adopt_local_handoff(sent, opts)
    assert {:ok, _} = Session.notify(a, "b", "still pending reconnect", opts)
    assert {:ok, %{wake: :sent}} = Session.info(final)
    refute_receive {:wake_attempt, _, _, _}
  end

  defp capture_handoff(source) do
    parent = self()

    target =
      spawn(fn ->
        receive do
          {:"$gen_call", _, {:adopt, snapshot}} -> send(parent, {:handoff, snapshot})
        end
      end)

    announce_winner(source, target)
    assert_receive {:handoff, snapshot}, 1_000
    assert {:ok, %{state: :parked}} = Session.info(source)
    snapshot
  end

  test "invalid wake bindings consume the inherited failure budget" do
    names = Mesh.Supervisor.names(__MODULE__)
    start_supervised!({Mesh.Adapter.Stub, name: names[:stub]})
    %{opts: opts, a: a, b: b} = mesh(__MODULE__, runtime: {WakeRuntime, [test: self()]})
    {:ok, pid} = SessionSup.attach(b, opts)
    :ok = Session.park(pid)
    {:parked, data} = :sys.get_state(pid)
    pending =
      Map.merge(snapshot(data, 1), %{
        state: :parked, wake: :pending, wake_target: {"t", "uid-b", "first"}, wake_failures: 1
      })

    assert {:ok, ^pid} = Session.adopt(pid, pending)
    assert_receive {:wake_attempt, "uid-b", "first", task}, 1_000
    wrong = %{b.runtime_binding | activation_id: "unrelated"}
    send(task, {:finish, {:ok, %{runtime_binding: wrong}}})
    wait_wake(pid, :idle, 2, 100)
    assert {:ok, _} = Session.notify(a, "b", "retry", opts)
    assert_receive {:wake_attempt, "uid-b", "first", retry}, 1_000
    send(retry, {:finish, {:ok, %{runtime_binding: %{b.runtime_binding | runtime_ref: ""}}}})
    wait_wake(pid, :idle, 3, 100)
    assert {:error, :overloaded} = Session.notify(a, "b", "blocked", opts)
  end

  defp wait_wake(pid, wake, failures, attempts) do
    case Session.info(pid) do
      {:ok, %{wake: ^wake, wake_failures: ^failures}} -> :ok
      _ when attempts > 0 ->
        Process.sleep(10)
        wait_wake(pid, wake, failures, attempts - 1)

      other -> flunk("unexpected wake state #{inspect(other)}")
    end
  end

  defp snapshot(data, seq) do
    data
    |> Map.take([:principal, :session_epoch, :topics, :pending, :consumed, :used_until, :inbox, :routes])
    |> Map.merge(%{source_incarnation: "source", transfer_seq: seq, state: :attached})
  end

  test "MCP publishes and revokes a DNS-safe route with the verified owner" do
    %{opts: opts, b: b} = mesh(__MODULE__)
    start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])})
    {:ok, _} = SessionSup.attach(b, opts)
    assert {:ok, %{route_id: id}} = MCP.call(b, "expose", %{"endpoint" => "web"}, opts)
    assert id =~ ~r/\A[0-9a-f]{32}\z/
    assert {:ok, %{owner_actor_uid: "uid-b", owner_zone: "reviewer", endpoint_name: "web"}} =
             RouteSync.lookup_route(id, opts)
    assert {:ok, %{removed: true}} = MCP.call(b, "unexpose", %{"route_id" => id}, opts)
    assert {:error, :revoked} = RouteSync.lookup_route(id, opts)
  end

  test "the local and ingress grants distinguish omitted and empty audiences" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__)
    start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])})
    {:ok, pid} = SessionSup.attach(b, opts)

    for {args, allowed} <- [
          {%{}, true},
          {%{"allow_principals" => []}, false},
          {%{"allow_groups" => []}, false},
          {%{"allow_zones" => []}, false},
          {%{"allow_zones" => ["client"]}, true}
        ] do
      assert {:ok, %{route_id: id} = local} =
               MCP.call(b, "expose", Map.put(args, "endpoint", "web"), opts)

      assert {:ok, grant} = RouteSync.lookup_route(id, opts)
      for key <- [:allow_principals, :allow_groups, :allow_zones] do
        assert Map.fetch!(local, key) == args[Atom.to_string(key)]
        assert Map.fetch!(grant, key) == Map.fetch!(local, key)
      end

      assert match?({:ok, _}, Session.route(pid, id, a, opts)) == allowed
      assert Mesh.Ingress.ExtAuthz.audience?(grant, a) == allowed
    end
  end

  test "a human without a verified runtime binding cannot publish an ingress grant" do
    %{opts: opts, b: b} = mesh(__MODULE__)
    start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])})
    for actor <- [
          %{b | runtime_binding: nil},
          put_in(b.runtime_binding.actor_uid, ""),
          put_in(b.runtime_binding.activation_id, " ")
        ] do
      {:ok, pid} = SessionSup.attach(actor, opts)
      assert {:error, :unauthorized} = MCP.call(actor, "expose", %{"endpoint" => "web"}, opts)
      assert :ok = Session.detach(pid)
    end

    assert [] = RouteSync.list_routes(opts)
  end

  test "only the tenant and durable owner can unexpose after detach and reattachment" do
    %{opts: opts, b: b, c: c} = mesh(__MODULE__)
    start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])})
    {:ok, pid} = SessionSup.attach(b, opts)
    {:ok, %{route_id: id}} = Session.expose(pid, %{endpoint: "web"}, opts)
    assert :ok = Session.detach(pid)
    {:ok, other} = SessionSup.attach(c, opts)
    {:ok, foreign} = SessionSup.attach(%{b | tenant_id: "other"}, opts)
    for wrong <- [other, foreign], do: assert({:error, :not_found} = Session.unexpose(wrong, id, opts))
    assert {:ok, _} = RouteSync.lookup_route(id, opts)
    restored = put_in(b.runtime_binding.activation_id, "restored")
    {:ok, next} = SessionSup.attach(restored, opts)
    assert {:attached, %{routes: routes}} = :sys.get_state(next)
    assert routes == %{}
    assert :ok = Session.unexpose(next, id, opts)
    assert {:error, :revoked} = RouteSync.lookup_route(id, opts)
  end

  test "a restarting route authority cannot acknowledge publication or revocation" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__)
    spec = {RouteSync, Keyword.put(opts, :name, opts[:route_sync])}
    start_supervised!(spec)
    {:ok, pid} = SessionSup.attach(b, opts)
    {:ok, %{route_id: id}} = Session.expose(pid, %{endpoint: "web"}, opts)
    {:ok, grant} = RouteSync.lookup_route(id, opts)
    stop_supervised!(RouteSync)
    assert {:error, :unavailable} = Session.unexpose(pid, id, opts)
    assert {:error, :unavailable} = Session.expose(pid, %{endpoint: "new"}, opts)
    assert {:ok, _} = Session.route(pid, id, a, opts)
    start_supervised!(spec)
    assert {:ok, _} = RouteSync.put_route(grant, opts)
    assert :ok = Session.unexpose(pid, id, opts)
    assert {:error, :revoked} = RouteSync.lookup_route(id, opts)
    assert {:error, :not_found} = Session.route(pid, id, a, opts)
  end

  test "the trusted reservation ID is released once, only after accepting the reply" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__)
    {:ok, owner} = SessionSup.attach(a, opts)
    {:ok, recipient} = SessionSup.attach(b, opts)
    event = [:mesh, :session, :reply_accepted]
    handler = make_ref()
    :ok = :telemetry.attach(handler, event, &__MODULE__.accepted/4, self())
    on_exit(fn -> :telemetry.detach(handler) end)
    assert {:ok, %{ask_id: "reserved"}} =
             Session.ask(owner, a, "b", "q", [ask_id: "reserved"] ++ opts)
    {:ok, [%{reply_to: token}]} = Session.mesh_inbox(recipient)
    assert {:ok, :accepted} = Session.reply(b, token, "yes", opts)
    assert_receive {:accepted, %{count: 1}, %{tenant_id: "t", ask_id: "reserved"}}
    assert {:ok, :replayed} = Session.reply(b, token, "yes", opts)
    refute_receive {:accepted, _, _}
  end

  def accepted(_, measurements, metadata, pid), do: send(pid, {:accepted, measurements, metadata})

  @tag :tmp_dir
  test "rotation verifies old reply keys and cookies across replicas", %{tmp_dir: dir} do
    first = {"v1", :crypto.strong_rand_bytes(32)}
    second = {"v2", :crypto.strong_rand_bytes(32)}
    old = start_supervised!({Keys, name: nil, reply_key: first}, id: :old)
    new = start_supervised!({Keys, name: nil, reply_keys: [second, first]}, id: :new)
    assert Keys.current_key(:reply_token, new) == second
    assert Keys.get_key(:reply_token, "v1", new) == {:ok, elem(first, 1)}
    assert Keys.mesh_jwt_key(old) in Keys.mesh_jwt_keys(new)
    assert {:ok, %{mesh_jwt: [{_, %JOSE.JWK{}}]}} =
             Keys.init(reply_key: second, mesh_jwt_key: first)
    assert {:stop, :invalid_reply_key} = Keys.init(reply_keys: [first, first])

    claims = %{
      tenant_id: "t", origin_id: "a", origin_actor_uid: "uid-a", ask_id: "inflight",
      replier_actor_id: "b", replier_actor_uid: "uid-b", expiry: System.system_time(:second) + 30
    }

    assert {:ok, reply} = Mesh.ReplyToken.mint(claims, keys_server: old)
    assert {:ok, ^claims} =
             Mesh.ReplyToken.verify(reply, principal("b", "reviewer"), keys_server: new)

    issuer = start_supervised!({Login, name: nil, keys_server: old}, id: :issuer)
    replica = start_supervised!({Login, name: nil, keys_server: new}, id: :replica)
    actor = principal("a", "client")
    {:ok, code} = Login.issue_handoff_code(actor, "route", login: issuer)
    {:ok, %{cookie_value: token}} = Login.exchange_handoff_code(code, "route", login: issuer)
    assert {:ok, %{actor_id: "a"}} = Login.verify_cookie(token, "route", login: replica)

    path = Path.join(dir, "keys")
    set_env("MESH_REPLY_KEYS_FILE", path)
    key = Base.encode64(elem(first, 1))

    for text <- [
          "v1:" <> key,
          Jason.encode!([%{kid: "v1", key: key}]),
          "keys:\n  - kid: v1\n    key: " <> key
        ] do
      File.write!(path, text)
      assert {:ok, %{reply_token: [^first]}} = Keys.init([])
    end

    File.write!(path, "v1:invalid")
    assert {:stop, :invalid_reply_key} = Keys.init([])
    System.delete_env("MESH_REPLY_KEYS_FILE")
    set_env("MESH_REPLY_KEY", key)
    assert {:ok, %{reply_token: [{_, decoded}]}} = Keys.init([])
    assert decoded == elem(first, 1)
    System.put_env("MESH_REPLY_KEY", "v1:" <> key)
    assert {:ok, %{reply_token: [^first]}} = Keys.init([])
  end

  defp set_env(key, value) do
    old = System.get_env(key)
    System.put_env(key, value)
    on_exit(fn -> if old, do: System.put_env(key, old), else: System.delete_env(key) end)
  end

  @tag :tmp_dir
  test "admin audit requires durable acknowledgement and never spools payloads", %{tmp_dir: dir} do
    audit = start_supervised!({Audit, name: nil, spool_dir: dir})
    assert :ok = Audit.record(:admin, %{actor_id: "id", payload: "secret"}, server: audit)
    file = Path.join(dir, "audit.jsonl")
    assert %{"action" => "admin", "actor_id" => "id"} = file |> File.read!() |> Jason.decode!()
    refute File.read!(file) =~ "secret"
    File.rm!(file)
    File.mkdir!(file)

    for action <- [:policy_reload, :explain, :admin] do
      assert {:error, :audit_unavailable} = Audit.record(action, %{}, server: audit)
    end

    assert :ok = Audit.record(:notify, %{}, server: audit)
    sink = fn _ -> raise "sink failed" end
    broken = start_supervised!({Audit, name: nil, sink_fun: sink}, id: :broken)
    assert {:error, :audit_unavailable} = Audit.record(:admin, %{}, server: broken)
    assert Process.alive?(broken)
  end

  test "shutdown marks readiness and bounds a stalled broker drain" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__, grace_ms: 5_000)
    {:ok, owner} = SessionSup.attach(a, opts)
    opts = Keyword.merge(opts, targets: [], meter_broker: self(), drain_deadline_ms: 150)
    task = Task.async(fn -> Mesh.Application.prep_stop(opts) end)
    assert_receive {:"$gen_call", _, :drain}, 1_000
    assert ^opts = Task.await(task, 1_000)
    assert Cluster.draining?(opts[:cluster])
    assert {:ok, %{state: :draining}} = Session.info(owner)
    assert {:error, :unavailable} = SessionSup.attach(b, opts)
    assert %{status: 503} = Plug.Test.conn(:get, "/readyz") |> Mesh.Router.call(opts)
  end

  test "the wake circuit gauge closes after cooldown without another request" do
    names = Mesh.Supervisor.names(__MODULE__)
    start_supervised!({Mesh.Adapter.Stub, name: names[:stub]})

    %{opts: opts} = mesh(__MODULE__,
      runtime: {FailingRuntime, []},
      limits: %{wake_breaker_threshold: 1, wake_breaker_cooldown_ms: 200}
    )

    key = {"t", "uid", "run"}
    assert {:ok, _} = Runtime.Wakes.reserve(opts, key, "reviewer", [])
    ref = Runtime.Wakes.request_reserved(opts, key, 1)
    assert_receive {:wake, 1, ^ref, {:error, :unavailable}}, 1_000
    assert %{cooldown: token} = :sys.get_state(opts[:wakes])
    assert is_reference(token)
    send(opts[:wakes], {:cooldown, make_ref()})
    assert %{cooldown: ^token} = :sys.get_state(opts[:wakes])
    assert :ets.lookup_element(opts[:metrics_table], :session_mesh_wake_circuit_open, 2) == 1
    Process.sleep(300)
    assert :ets.lookup_element(opts[:metrics_table], :session_mesh_wake_circuit_open, 2) == 0
  end

  test "explain distinguishes explicit zones from live actor identities locally and over HTTP" do
    %{opts: opts, sup: sup, a: a, b: b} = mesh(__MODULE__, http: true)
    opts = Keyword.merge(opts, credential: "admin", control_url: false)
    assert {:error, :not_found} = CLI.run(~w(explain --tenant t client reviewer), opts)
    assert {:ok, %{reason: :direct_rule}} = CLI.run(~w(explain --tenant t --zone client reviewer), opts)
    assert {:ok, %{reason: :direct_rule}} = CLI.run(~w(explain --tenant t zone:client zone:reviewer), opts)
    {:ok, _} = SessionSup.attach(a, opts)
    {:ok, _} = SessionSup.attach(b, opts)
    {{Bandit, _}, listener, _, _} =
      Enum.find(Supervisor.which_children(sup), &match?({{Bandit, _}, _, _, _}, &1))
    {:ok, {_, port}} = ThousandIsland.listener_info(listener)
    remote = [control_url: "http://127.0.0.1:#{port}", credential: "admin"]
    assert {:ok, %{"reason" => "direct_rule"}} = CLI.run(~w(explain --tenant t a b), remote)
    assert {:error, :not_found} = CLI.run(~w(explain --tenant t a missing), remote)
    assert {:error, :forbidden} = CLI.run(~w(explain --tenant t a b), [credential: "a"] ++ remote)
  end

  test "child arguments redact legacy PostgreSQL passwords" do
    dsn = "postgres://user:private-password@db.example/test"

    for module <- [Mesh.Store.Mailbox, Mesh.Store.Route] do
      spec = module.child_spec(backend: :postgres, dsn: dsn)
      refute inspect(spec) =~ "private-password"
      assert {^module, :start_link, [opts]} = spec.start
      refute Keyword.has_key?(opts, :dsn)
      assert opts[:dsn_fn].() == dsn
    end
  end
end
