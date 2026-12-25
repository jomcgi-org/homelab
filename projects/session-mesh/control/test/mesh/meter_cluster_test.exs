defmodule Mesh.Meter.ClusterTest do
  use ExUnit.Case, async: false
  import Mesh.TestSupport
  alias Mesh.{Adapter.Stub, Config, Router}
  alias Mesh.Meter.{Broker, GRPC, Outbox}

  @bin System.get_env("METER_ADAPTER_BIN") || System.find_executable("meter-adapter")
  if !@bin, do: @moduletag(skip: "requires METER_ADAPTER_BIN")
  @moduletag :tmp_dir

  @cash "provider_cash_exposure"
  @account "tenant:t|#{@cash}"

  test "each replica settles the attempts of the others", %{tmp_dir: dir} do
    {_, 0} = System.cmd("epmd", ["-daemon"], env: [{"ERL_EPMD_ADDRESS", "127.0.0.1"}])
    {endpoint, admin} = ledger(dir)
    config = config(endpoint)

    key = {"test", :crypto.strong_rand_bytes(32)}
    options = [config: config, initial_policy: policy(), allow_insecure_dist: true, reply_key: key]
    cookie = :crypto.strong_rand_bytes(24) |> Base.url_encode64() |> String.to_charlist()
    [a, b, c] = for i <- 1..3, do: peer(i, cookie, dir, options)
    for {x, y} <- [{a, b}, {b, c}, {a, c}], do: assert(remote(x, Node, :connect, [y.name]))
    opts = [config: config]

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

  defp post(peer, action, body, opts) do
    path = "/.mesh/meter/#{action}"
    conn = remote(peer, Plug.Test, :conn, [:post, path, Jason.encode!(body)])
    conn = %{conn | req_headers: [{"authorization", "Bearer broker.jwt.sig"}]}
    conn = remote(peer, Router, :call, [conn, opts])
    {conn.status, Jason.decode!(conn.resp_body)}
  end

  defp config(endpoint) do
    {:ok, config} =
      Config.validate(%{
        http: %{enabled: false},
        extensions: %{meter: %{enabled: true, charge_token_mint_zones: ["broker"]}},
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
    peer
  end

  defp ledger(dir, listen \\ "127.0.0.1:0") do
    account = %{
      subjects: [%{kind: "tenant", id: "t"}],
      unit_kind: @cash,
      balance: 100_000,
      outstanding_cap: 100_000,
      strategy: "bucket"
    }

    path = Path.join(dir, "fixture.json")
    File.write!(path, Jason.encode!(%{accounts: [account]}))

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

  defp reconcile(url) do
    client = __MODULE__.Client
    if !Process.whereis(client), do: start_supervised!({Finch, name: client})
    assert {:ok, %{status: 200, body: body}} = Finch.request(Finch.build(:get, url), client)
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
