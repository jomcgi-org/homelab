defmodule Mesh.Meter.ClusterTest do
  use ExUnit.Case, async: false
  import Mesh.TestSupport
  alias Mesh.{Adapter.Stub, Config, RouteSync, Router, StreamProxy}
  alias Mesh.Ingress.Hostname
  alias Mesh.Meter.{Broker, GRPC, Outbox}

  @bin System.get_env("METER_ADAPTER_BIN") || System.find_executable("meter-adapter")
  if !@bin, do: @moduletag(skip: "requires METER_ADAPTER_BIN")
  @moduletag :tmp_dir

  @cash "provider_cash_exposure"
  @account "tenant:t|#{@cash}"

  test "each replica settles the attempts of the others", %{tmp_dir: dir} do
    {[a, b, c], opts, admin} = replicas(dir)

    assert {200, %{"handle" => handle, "attempt_id" => id}} = post(a, :admit, call("one"), opts)
    settle = %{handle: handle, actual_units: 1_250}
    assert {200, %{"overage_units" => 250} = receipt} = post(b, :settle, settle, opts)
    assert {200, ^receipt} = post(c, :settle, settle, opts)
    assert {200, ^receipt} = post(c, :settle, %{attempt_id: id, actual_units: 1_250}, opts)
    assert {409, _} = post(b, :settle, %{settle | actual_units: 1}, opts)
    assert %{"total_debited" => %{@account => 1_250}} = reconcile(admin)
    # Only the owner has the attempt in its journal.
    assert for(p <- [a, b, c], do: length(remote(p, Outbox, :all_attempts, []))) == [1, 0, 0]

    # A caller that lost the reply has only its own key.
    assert {200, _} = post(a, :admit, call("two"), opts)
    assert {200, %{"charged_units" => 0}} = post(c, :settle, %{idempotency_key: "two"}, opts)
    assert {404, _} = post(c, :settle, %{idempotency_key: "three"}, opts)

    # The owner restarts between the two requests.
    assert {200, %{"handle" => handle}} = post(a, :admit, call("four"), opts)
    settle = %{handle: handle, actual_units: 300}
    assert :ok = remote(a, Application, :stop, [:session_mesh])

    for ids <- [%{handle: handle}, %{idempotency_key: "four"}] do
      assert {503, %{"error" => "owner_unavailable"}} =
               post(b, :settle, Map.put(ids, :actual_units, 300), opts)
    end

    assert {:ok, _} = remote(a, Application, :ensure_all_started, [:session_mesh])
    assert {200, %{"charged_units" => 300}} = post(b, :settle, settle, opts)
    ledger = reconcile(admin)
    assert ledger["total_debited"] == %{@account => 1_550}
    assert ledger["balances"] == %{@account => 100_000 - 1_550}
    assert ledger["active_reservations"] == 0
  end

  # The callers behave like factory-broker: they repeat each request without an
  # answer at any replica, and release an admission by its key.
  @tag timeout: 120_000
  test "random traffic balances the books after restarts and outages", %{tmp_dir: dir} do
    {peers, opts, admin} = replicas(dir)
    seed = 2702
    :rand.seed(:exsss, {seed, 0, 0})

    faults =
      Enum.shuffle([:none, :outage, :outage, :outage, :restart, :restart, :kill, :kill, :kill])

    {open, ended} =
      for {fault, round} <- Enum.with_index(faults), reduce: {[], []} do
        {open, ended} ->
          # A kill can lose an admission that the journal does not have yet, so it
          # comes while calls are open but no request runs.
          if fault == :kill, do: kill_broker(Enum.random(peers))
          late = for call <- open, do: fn -> finish(peers, opts, call) end
          new = for i <- 1..14, do: fn -> traffic(peers, opts, "s#{seed}-#{round}-#{i}") end

          tasks =
            for {run, i} <- Enum.with_index(late ++ new) do
              Task.async(fn ->
                :rand.seed(:exsss, {seed, round, i})
                Process.sleep(:rand.uniform(40))
                run.()
              end)
            end

          disturb(fault, Enum.random(peers), admin)
          {next, done} = tasks |> Task.await_many(60_000) |> Enum.split_with(&(elem(&1, 0) == :open))
          for peer <- peers, do: settled(peer)
          {next, done ++ ended}
      end

    ended = for(call <- open, do: finish(peers, opts, call)) ++ ended
    for _ <- 1..2, peer <- peers, do: settled(peer)

    spent = Enum.sum(for {:settled, units} <- ended, do: units)
    held = Enum.sum(for {:uncertain, units} <- ended, do: units)
    assert spent > 0 and held > 0
    ledger = reconcile(admin)
    assert ledger["total_debited"] == %{@account => spent}
    assert ledger["balances"] == %{@account => 100_000 - spent - held}
    assert ledger["active_reservations"] == 0
    for peer <- peers, do: assert(remote(peer, Outbox, :charges, []) == [])
  end

  defp traffic(peers, opts, key) do
    estimate = :rand.uniform(200)
    request = %{call(key) | estimated_units: estimate}

    case send_to(Enum.random(peers), :admit, request, opts) do
      {200, %{"handle" => handle, "attempt_id" => id}} ->
        ids = Enum.random([%{handle: handle}, %{attempt_id: id}, %{idempotency_key: key}])
        call = {:open, ids, estimate}
        if :rand.uniform(3) == 1, do: call, else: finish(peers, opts, call)

      {503, _} ->
        # The mesh may hold the estimate, or it never got the request.
        assert {status, _} = persist(peers, :settle, %{idempotency_key: key}, opts)
        assert status in [200, 404]
        {:released, 0}
    end
  end

  defp finish(peers, opts, {:open, ids, estimate}) do
    {outcome, {_, cost} = result} =
      if :rand.uniform(6) == 1 do
        {%{uncertain: true}, {:uncertain, estimate}}
      else
        units = Enum.random([0, estimate, :rand.uniform(estimate), estimate + :rand.uniform(200)])
        {%{actual_units: units}, {:settled, units}}
      end

    # Two copies of one settlement get one receipt.
    copies =
      for _ <- 1..2 do
        Task.async(fn -> persist(peers, :settle, Map.merge(ids, outcome), opts) end)
      end

    assert [{200, receipt}, {200, receipt}] = Task.await_many(copies, 60_000)
    assert receipt["charged_units"] + receipt["overage_units"] == cost
    result
  end

  defp persist(peers, action, body, opts, left \\ 1_000) do
    case send_to(Enum.random(peers), action, body, opts) do
      {503, _} when left > 0 ->
        Process.sleep(20)
        persist(peers, action, body, opts, left - 1)

      reply ->
        reply
    end
  end

  # A replica that stops gives no answer at all. After its start, the identity
  # stub refuses each token until the test adds it.
  defp send_to(peer, action, body, opts) do
    with {401, _} <- post(peer, action, body, opts), do: {503, nil}
  catch
    _, _ -> {503, nil}
  end

  defp disturb(:outage, _, admin) do
    outage(admin, true)
    Process.sleep(60)
    outage(admin, false)
  end

  defp disturb(:restart, peer, _) do
    Process.sleep(10)
    :ok = remote(peer, Application, :stop, [:session_mesh])
    {:ok, _} = remote(peer, Application, :ensure_all_started, [:session_mesh])
    :ok = remote(peer, Stub, :put_token, [Stub, "broker.jwt.sig", principal("broker", "broker")])
  end

  defp disturb(_, _, _), do: :ok

  defp kill_broker(peer) do
    pid = remote(peer, Process, :whereis, [Broker])
    true = remote(peer, Process, :exit, [pid, :kill])
    eventually(fn -> remote(peer, Process, :whereis, [Broker]) not in [pid, nil] end)
  end

  defp settled(peer) do
    assert {:ok, _} = remote(peer, Broker, :recover_outbox, [])
    assert :ok = remote(peer, Broker, :flush_all, [])
  end

  test "a replica finds the charge handle of a stream on another one", %{tmp_dir: dir} do
    {_, 0} = System.cmd("epmd", ["-daemon"], env: [{"ERL_EPMD_ADDRESS", "127.0.0.1"}])

    # This ledger needs an account for each prefix of the subjects.
    user_a =
      "h_" <>
        String.slice(Base.url_encode64(:crypto.hash(:sha256, "a"), padding: false), 0, 32)

    path =
      for {kind, id} <- [tenant: "t", atespace: "space", user: user_a, actor: "app", actor_uid: "uid-app"],
          do: %{kind: kind, id: id}

    {endpoint, _} = ledger(dir, "127.0.0.1:0", for(n <- 1..5, do: Enum.take(path, n)))
    config = config(endpoint)
    key = {"test", :crypto.strong_rand_bytes(32)}
    options = [config: config, initial_policy: policy(), allow_insecure_dist: true, reply_key: key]
    cookie = :crypto.strong_rand_bytes(24) |> Base.url_encode64() |> String.to_charlist()
    [a, b, c] = for i <- 1..3, do: peer(i, cookie, dir, options)
    for {x, y} <- [{a, b}, {b, c}, {a, c}], do: assert(remote(x, Node, :connect, [y.name]))
    # Only the first replica runs a proxy, so the others give no answer.
    for {module, extra} <- [{RouteSync, [clustered: false]}, {StreamProxy, [auto_renew: true]}] do
      args = [module, [config: config, name: module] ++ extra, [name: module]]
      assert {:ok, _} = remote(a, GenServer, :start, args)
    end

    route = %{
      route_id: Hostname.mint_route_id(),
      shard: "dev",
      tenant_id: "t",
      owner_actor_id: "app",
      owner_actor_uid: "uid-app",
      owner_zone: "reviewer",
      activation_id: "first",
      runtime_ref: "space/app",
      upstream_url: "http://127.0.0.1:1",
      interstitial_enabled: false
    }

    {:ok, route} = remote(a, RouteSync, :put_route, [route, []])
    # The process that opens a stream owns it, so it must outlive this call.
    owner = remote(a, :erlang, :spawn, [:timer, :sleep, [:infinity]])
    open = {:open, route, principal("a", "client"), nil, "handle-1"}
    remote(a, :erlang, :send, [StreamProxy, {:"$gen_call", {owner, make_ref()}, open}])
    assert remote(a, StreamProxy, :active_stream_count, []) == 1

    opts = [config: config]

    call = fn id ->
      call(id)
      |> Map.delete(:subjects)
      |> Map.merge(%{charge_handle: "handle-1", actor_uid: "uid-app"})
    end

    for {p, i} <- Enum.with_index([a, b, c]) do
      assert {200, %{"handle" => handle}} = post(p, :admit, call.("app-#{i}"), opts, "edge.jwt.sig")
      settle = %{handle: handle, actual_units: 10}
      assert {200, _} = post(b, :settle, settle, opts, "edge.jwt.sig")
    end

    {:ok, _} = remote(a, RouteSync, :revoke_route, ["t", route.route_id, []])
    assert {403, _} = post(c, :admit, call.("app-4"), opts, "edge.jwt.sig")
    # A replica that is gone holds no stream.
    :peer.stop(a.control)
    assert {403, _} = post(c, :admit, call.("app-5"), opts, "edge.jwt.sig")
  end
  test "the shared channel connects again after the ledger restarts", %{tmp_dir: dir} do
    {endpoint, _} = ledger(dir)
    keys = start_supervised!({Mesh.Keys, name: nil})
    outbox = start_supervised!({Outbox, name: nil, data_dir: Path.join(dir, "journal")})

    broker =
      start_supervised!(
        {Broker,
         name: nil,
         holder_id: "pod",
         outbox: outbox,
         keys_server: keys,
         adapter: GRPC,
         adapter_opts: [endpoint: endpoint]}
      )

    eventually(fn -> :sys.get_state(broker).rpc[:channel] != nil end)
    channel = :sys.get_state(broker).rpc[:channel]
    assert {:ok, _} = execute(broker, "before")
    stop_ledger()
    assert {:error, :ledger_unavailable} = execute(broker, "during")
    {^endpoint, _} = ledger(dir, endpoint)
    eventually(fn -> match?({:ok, _}, execute(broker, Mesh.Meter.Ledger.random_id())) end)
    assert :sys.get_state(broker).rpc[:channel] == channel
  end

  defp execute(broker, id) do
    claims = %{
      jti: id,
      tenant_id: "t",
      subjects: [%{kind: "tenant", id: "t"}],
      session_id: "s",
      actor_uid: "actor",
      activation_id: "a",
      request_id: id,
      trace_id: id,
      limits: [%{unit_kind: @cash, max_units: 100}],
      exp: System.system_time(:second) + 300
    }

    basis = %{model: "mock", input_tokens_est: 1, max_output_tokens: 1}
    spec = %{claims: claims, unit_kind: @cash, cost_basis: basis, estimated_units: 1}
    Broker.execute_call(spec, fn -> {:ok, :done, 1} end, broker: broker)
  end

  defp call(id) do
    %{
      subjects: [%{kind: "tenant", id: "t"}],
      unit_kind: @cash,
      estimated_units: 1_000,
      request_id: id,
      actor_uid: "uid-1",
      activation_id: "uid-1",
      session_id: "turn-1",
      trace_id: "trace-1",
      cost_basis: %{model: "mock"}
    }
  end

  defp post(peer, action, body, opts, token \\ "broker.jwt.sig") do
    path = "/.mesh/meter/#{action}"
    conn = remote(peer, Plug.Test, :conn, [:post, path, Jason.encode!(body)])
    conn = %{conn | req_headers: [{"authorization", "Bearer " <> token}]}
    conn = remote(peer, Router, :call, [conn, opts])
    {conn.status, Jason.decode!(conn.resp_body)}
  end

  defp replicas(dir) do
    {_, 0} = System.cmd("epmd", ["-daemon"], env: [{"ERL_EPMD_ADDRESS", "127.0.0.1"}])
    {endpoint, admin} = ledger(dir)
    config = config(endpoint)

    key = {"test", :crypto.strong_rand_bytes(32)}
    options = [config: config, initial_policy: policy(), allow_insecure_dist: true, reply_key: key]
    cookie = :crypto.strong_rand_bytes(24) |> Base.url_encode64() |> String.to_charlist()
    [a, b, c] = peers = for i <- 1..3, do: peer(i, cookie, dir, options)
    for {x, y} <- [{a, b}, {b, c}, {a, c}], do: assert(remote(x, Node, :connect, [y.name]))
    {peers, [config: config], admin}
  end

  defp config(endpoint) do
    {:ok, config} =
      Config.validate(%{
        http: %{enabled: false},
        extensions: %{
          meter: %{
            enabled: true,
            charge_token_mint_zones: ["broker"],
            charge_handle_admit_zones: ["edge"]
          }
        },
        adapters: %{meter: %{endpoint: endpoint}}
      })

    config
  end

  defp peer(i, cookie, dir, opts) do
    args = ~w(+S 2:2 -kernel inet_dist_use_interface {127,0,0,1})c

    {:ok, control, name} =
      :peer.start(%{
        name: :peer.random_name(~c"meter_#{i}"),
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
    :ok = remote(peer, Stub, :put_token, [Stub, "broker.jwt.sig", principal("broker", "broker")])
    :ok = remote(peer, Stub, :put_token, [Stub, "edge.jwt.sig", principal("edge", "edge")])
    peer
  end

  defp ledger(dir, listen \\ "127.0.0.1:0", paths \\ [[%{kind: "tenant", id: "t"}]]) do
    accounts =
      for subjects <- paths do
        %{
          subjects: subjects,
          unit_kind: @cash,
          balance: 100_000,
          outstanding_cap: 100_000,
          strategy: "bucket"
        }
      end

    path = Path.join(dir, "fixture.json")
    File.write!(path, Jason.encode!(%{accounts: accounts}))

    port =
      Port.open({:spawn_executable, @bin}, [
        :binary,
        :exit_status,
        {:line, 1024},
        args: ["--listen", listen, "--fixture", path]
      ])

    {:os_pid, pid} = Port.info(port, :os_pid)
    Process.put(:ledger, {port, pid})
    on_exit(fn -> System.cmd("kill", ["-TERM", to_string(pid)], stderr_to_stdout: true) end)
    assert_receive {^port, {:data, {:eol, "READY " <> endpoint}}}, 5_000
    assert_receive {^port, {:data, {:eol, "ADMIN " <> admin}}}, 5_000
    {endpoint, "http://#{admin}/admin/reconcile"}
  end

  defp stop_ledger do
    {port, pid} = Process.get(:ledger)
    System.cmd("kill", ["-KILL", to_string(pid)])
    assert_receive {^port, {:exit_status, _}}, 5_000
  end

  defp reconcile(url), do: admin(Finch.build(:get, url))

  defp outage(url, down?) do
    url = String.replace_suffix(url, "reconcile", "outage")
    json = [{"content-type", "application/json"}]
    admin(Finch.build(:post, url, json, Jason.encode!(%{down: down?})))
  end

  defp admin(request) do
    client = __MODULE__.Client
    if !Process.whereis(client), do: start_supervised!({Finch, name: client})
    assert {:ok, %{status: 200, body: body}} = Finch.request(request, client)
    Jason.decode!(body)
  end

  defp remote(peer, mod, fun, args), do: :peer.call(peer.control, mod, fun, args, 30_000)

  defp eventually(fun, attempts \\ 600)
  defp eventually(fun, 0), do: assert(fun.())

  defp eventually(fun, attempts) do
    unless fun.() do
      Process.sleep(20)
      eventually(fun, attempts - 1)
    end
  end
end
