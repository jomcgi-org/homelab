defmodule Mesh.RuntimePoolTest do
  # Calls :ssl.clear_pem_cache/0, which refreshes every cached PEM path in the VM.
  use ExUnit.Case, async: false
  alias Mesh.Adapter.GRPC, as: Runtime
  alias Mesh.Adapter.GRPC.Pool
  alias Mesh.{Config, V1}

  @moduletag :tmp_dir
  @curve [key: {:namedCurve, :secp384r1}, digest: :sha384]

  # Report the client port of each call. One port is one connection.
  defmodule Server do
    import Plug.Conn
    def init(parent), do: parent

    def call(conn, parent) do
      {:ok, <<0, size::32, payload::binary-size(size)>>, conn} = read_body(conn)
      method = Path.basename(conn.request_path)
      timeout = get_req_header(conn, "grpc-timeout")
      send(parent, {:rpc, get_peer_data(conn).port, method, timeout})
      {status, body} = reply(method, payload)

      conn = if status, do: put_resp_header(conn, "grpc-status", status), else: conn

      conn
      |> put_resp_content_type("application/grpc", nil)
      |> send_resp(200, body)
    end

    defp reply("VerifyCaller", payload) do
      case V1.VerifyCallerRequest.decode(payload).credential do
        "hang" ->
          Process.sleep(:infinity)

        "unknown" ->
          {"2", ""}

        # A body that is valid, but without the status that must end it.
        "unfinished" ->
          {nil, "valid" |> verified() |> elem(1)}

        "garbage" ->
          {"0", <<0, 3::32, 255, 255, 255>>}

        "short" ->
          {"0", <<0, 9::32, 1>>}

        "valid" = credential ->
          verified(credential)
      end
    end

    defp reply("LookupRoute", _),
      do: frame(%V1.LookupRouteResponse{tenant_id: "t", actor_uid: "uid"})

    defp reply("ResolveEndpoint", _), do: frame(%V1.ResolveEndpointResponse{runtime_binding: runtime()})
    defp reply("Wake", _), do: frame(%V1.WakeResponse{runtime_binding: runtime()})

    defp runtime,
      do: %V1.RuntimeBinding{actor_uid: "uid", activation_id: "run", runtime_ref: "pod"}

    defp verified("valid") do
      frame(%V1.VerifyCallerResponse{
        principal: %V1.Principal{
          actor_id: "a",
          tenant_id: "t",
          zone: "client",
          expires_at: %Google.Protobuf.Timestamp{seconds: System.system_time(:second) + 120}
        }
      })
    end

    defp frame(message) do
      body = message.__struct__.encode(message)
      {"0", <<0, byte_size(body)::32, body::binary>>}
    end
  end

  defp serve(options \\ []) do
    {id, options} = Keyword.pop(options, :id, :server)
    {transport, options} = Keyword.pop(options, :transport, [])

    listener =
      start_supervised!(
        {Bandit,
         Keyword.merge(
           [
             plug: {Server, self()},
             ip: {127, 0, 0, 1},
             port: 0,
             startup_log: false,
             thousand_island_options: [shutdown_timeout: 10, transport_options: transport]
           ],
           options
         )},
        id: id
      )

    {:ok, {_, port}} = ThousandIsland.listener_info(listener)
    port
  end

  defp pool(ctx, endpoint, options \\ []) do
    name = Module.concat(__MODULE__, "Pool#{:erlang.phash2(ctx.test)}")
    settings = [name: name, endpoint: endpoint, size: 3, check_ms: 20]
    start_supervised!({Pool, Keyword.merge(settings, options)})
    [endpoint: endpoint, pool: name, timeout: 2_000, auth_token: ""]
  end

  defp channels(opts), do: for({slot, ch} when is_integer(slot) <- :ets.tab2list(opts[:pool]), do: ch)
  defp refs(opts), do: opts |> channels() |> Enum.map(& &1.ref) |> Enum.sort()

  defp eventually(check, tries \\ 300) do
    cond do
      check.() -> :ok
      tries == 0 -> flunk("condition not met")
      true -> Process.sleep(20) && eventually(check, tries - 1)
    end
  end

  defp full(opts), do: eventually(fn -> length(channels(opts)) == 3 end)

  defp ports(seen \\ []) do
    receive do
      {:rpc, port, _, _} -> ports([port | seen])
    after
      0 -> seen
    end
  end

  test "sequential and concurrent calls share the pooled connections", ctx do
    opts = pool(ctx, "127.0.0.1:#{serve()}")
    full(opts)
    before = refs(opts)

    for _ <- 1..20 do
      assert {:ok, %{actor_id: "a"}} = Runtime.verify_caller("valid", opts)
      assert {:ok, %{actor_uid: "uid"}} = Runtime.lookup_route("t", "web", opts)
      assert {:ok, _} = Runtime.resolve_endpoint("t", "uid", opts)
      assert {:ok, _} = Runtime.wake("t", "uid", "run", opts)
    end

    1..300
    |> Task.async_stream(fn _ -> assert {:ok, _} = Runtime.lookup_route("t", "web", opts) end,
      max_concurrency: 100
    )
    |> Stream.run()

    ports = ports()
    assert length(ports) == 380
    assert length(Enum.uniq(ports)) == 3
    assert refs(opts) == before
    # Neither the calls nor their workers leave a process or a message here.
    assert {:messages, []} = Process.info(self(), :messages)
  end

  test "the pool reconnects after the server drops every connection", ctx do
    port = serve()
    opts = pool(ctx, "127.0.0.1:#{port}")
    full(opts)
    before = refs(opts)
    :ok = stop_supervised(:server)
    assert {:error, :unavailable} = Runtime.verify_caller("valid", opts)
    eventually(fn -> channels(opts) == [] end)

    serve(port: port)
    # The call does not wait for the pool.
    assert {:ok, _} = Runtime.verify_caller("valid", opts)
    full(opts)
    assert MapSet.disjoint?(MapSet.new(before), MapSet.new(refs(opts)))
    ports()
    for _ <- 1..12, do: assert({:ok, _} = Runtime.verify_caller("valid", opts))
    assert length(Enum.uniq(ports())) == 3
  end

  test "a call moves to another channel when its own closed", ctx do
    port = serve()
    # Without the regular check, only the callers and the monitor see a loss.
    opts = pool(ctx, "127.0.0.1:#{port}", check_ms: 60_000)
    full(opts)
    before = refs(opts)
    :ok = stop_supervised(:server)
    serve(port: port)

    # Each channel still names a live process, but its socket is closed.
    for ch <- channels(opts), do: assert(Process.alive?(ch.adapter_payload.conn_pid))
    for _ <- 1..12, do: assert({:ok, _} = Runtime.verify_caller("valid", opts))
    eventually(fn -> MapSet.disjoint?(MapSet.new(before), MapSet.new(refs(opts))) end)
    full(opts)

    [victim | _] = channels(opts)
    Process.exit(victim.adapter_payload.conn_pid, :kill)
    for _ <- 1..12, do: assert({:ok, _} = Runtime.lookup_route("t", "web", opts))
    eventually(fn -> victim.ref not in refs(opts) and length(channels(opts)) == 3 end)
  end

  test "a server that never answers costs one deadline and its channel", ctx do
    opts = pool(ctx, "127.0.0.1:#{serve()}", check_ms: 60_000)
    full(opts)
    before = refs(opts)
    started = System.monotonic_time(:millisecond)
    assert {:error, :timeout} = Runtime.verify_caller("hang", Keyword.put(opts, :timeout, 100))
    assert System.monotonic_time(:millisecond) - started < 2_000
    assert length(ports()) == 1
    eventually(fn -> length(refs(opts) -- before) == 1 and length(channels(opts)) == 3 end)
    assert {:ok, _} = Runtime.verify_caller("valid", opts)
  end

  test "a status from the server neither repeats the call nor drops the channel", ctx do
    opts = pool(ctx, "127.0.0.1:#{serve()}")
    full(opts)
    before = refs(opts)
    assert {:error, :unavailable} = Runtime.verify_caller("unknown", opts)
    assert length(ports()) == 1
    assert refs(opts) == before
  end

  test "an incomplete or malformed answer never verifies a caller", ctx do
    opts = pool(ctx, "127.0.0.1:#{serve()}")
    full(opts)

    for credential <- ["unfinished", "garbage", "short"] do
      assert {credential, {:error, :unavailable}} ==
               {credential, Runtime.verify_caller(credential, opts)}
    end

    assert {:ok, _} = Runtime.verify_caller("valid", opts)
  end

  test "requests larger than the send window all arrive", ctx do
    opts = pool(ctx, "127.0.0.1:#{serve()}", size: 1)
    eventually(fn -> length(channels(opts)) == 1 end)
    id = String.duplicate("x", 200_000)

    results =
      1..20
      |> Task.async_stream(fn n -> Runtime.lookup_route("t", if(rem(n, 2) == 0, do: id, else: "web"), opts) end,
        max_concurrency: 20
      )
      |> Enum.map(fn {:ok, result} -> elem(result, 0) end)

    assert results == List.duplicate(:ok, 20)
    assert length(Enum.uniq(ports())) == 1
    %{calls: calls, unsent: unsent} = :sys.get_state(hd(channels(opts)).adapter_payload.conn_pid)
    assert {map_size(calls), unsent} == {0, []}
  end

  # One connection, and the process that owns it.
  defp channel(port) do
    {:ok, channel} = Runtime.connect([endpoint: "127.0.0.1:#{port}"], 2_000)
    on_exit(fn -> GRPC.Stub.disconnect(channel) end)
    {[channel: channel, auth_token: ""], channel.adapter_payload.conn_pid}
  end

  defp await_queued(conn) do
    eventually(fn ->
      {:messages, messages} = Process.info(conn, :messages)
      Enum.any?(messages, &match?({:"$gen_call", _, call} when elem(call, 0) == :call, &1))
    end)
  end

  defp calls(conn), do: :sys.get_state(conn).calls

  test "a call that waits past its deadline is never sent" do
    {opts, conn} = channel(serve())
    :ok = :sys.suspend(conn)
    wake = Task.async(fn -> Runtime.wake("t", "uid", "run", [timeout: 100] ++ opts) end)
    await_queued(conn)
    Process.sleep(150)
    # The caller still waits, but the connection is free too late.
    assert Task.yield(wake, 0) == nil
    :ok = :sys.resume(conn)
    assert {:error, :timeout} = Task.await(wake)

    # Here the caller gives up while the connection is still busy.
    :ok = :sys.suspend(conn)
    assert {:error, :timeout} = Runtime.wake("t", "uid", "run", [timeout: 50] ++ opts)
    :ok = :sys.resume(conn)

    # The connection stays good, and the server saw only this call.
    assert {:ok, _} = Runtime.lookup_route("t", "web", opts)
    assert_received {:rpc, _, "LookupRoute", _}
    refute_received {:rpc, _, "Wake", _}
    assert calls(conn) == %{}
  end

  test "a call whose caller died in the queue is never sent" do
    {opts, conn} = channel(serve())
    :ok = :sys.suspend(conn)
    caller = spawn(fn -> Runtime.wake("t", "uid", "run", opts) end)
    await_queued(conn)
    Process.exit(caller, :kill)
    :ok = :sys.resume(conn)
    assert {:ok, _} = Runtime.lookup_route("t", "web", opts)
    assert_received {:rpc, _, "LookupRoute", _}
    refute_received {:rpc, _, "Wake", _}
  end

  test "the server gets only the time that is left" do
    {opts, conn} = channel(serve())
    :ok = :sys.suspend(conn)
    call = Task.async(fn -> Runtime.lookup_route("t", "web", [timeout: 5_000] ++ opts) end)
    await_queued(conn)
    Process.sleep(200)
    :ok = :sys.resume(conn)
    assert {:ok, _} = Task.await(call)
    assert_received {:rpc, _, "LookupRoute", [timeout]}
    assert {left, "m"} = Integer.parse(timeout)
    assert left in 1..4_800
  end

  test "the end of a caller resets its open call" do
    {opts, conn} = channel(serve())
    # The deadline is far away, so only the end of the caller can reset the call.
    local = [allow_insecure_local: true, timeout: 60_000] ++ opts
    caller = spawn(fn -> Runtime.verify_caller("hang", local) end)
    assert_receive {:rpc, _, "VerifyCaller", _}, 1_000
    assert map_size(calls(conn)) == 1
    Process.exit(caller, :kill)
    eventually(fn -> calls(conn) == %{} end)
    assert Mint.HTTP2.open_request_count(:sys.get_state(conn).conn) == 0
    assert {:ok, _} = Runtime.lookup_route("t", "web", opts)
  end

  test "the rest of a large request is not sent after the deadline" do
    {:ok, listener} = :gen_tcp.listen(0, [:binary, active: false, ip: {127, 0, 0, 1}])
    {:ok, port} = :inet.port(listener)
    test = self()

    # A server that gives no more window until the test permits it.
    server =
      Task.async(fn ->
        {:ok, socket} = :gen_tcp.accept(listener)
        :ok = :gen_tcp.send(socket, <<0::24, 4, 0, 0::32>>)
        {:ok, _preface} = :gen_tcp.recv(socket, 24)
        await_data(socket, 65_535)
        send(test, :full)
        receive do: (:open -> :ok)
        for id <- [0, 3], do: :ok = :gen_tcp.send(socket, <<4::24, 8, 0, id::32, 1_000_000::32>>)
        next_frame(socket)
      end)

    {opts, _} = channel(port)
    id = String.duplicate("x", 200_000)
    call = Task.async(fn -> Runtime.lookup_route("t", id, [timeout: 300] ++ opts) end)
    assert_receive :full, 2_000
    Process.sleep(350)
    send(server.pid, :open)
    # RST_STREAM with CANCEL, and no more DATA.
    assert {3, <<8::32>>} = Task.await(server)
    assert {:error, :timeout} = Task.await(call)
  end

  defp await_data(_, left) when left <= 0, do: :ok

  defp await_data(socket, left) do
    case frame(socket) do
      {0, data} -> await_data(socket, left - byte_size(data))
      _ -> await_data(socket, left)
    end
  end

  # SETTINGS and WINDOW_UPDATE say nothing about the call.
  defp next_frame(socket) do
    case frame(socket) do
      {type, _} when type in [4, 8] -> next_frame(socket)
      frame -> frame
    end
  end

  defp frame(socket) do
    {:ok, <<size::24, type, _flags, _stream::32>>} = :gen_tcp.recv(socket, 9, 2_000)
    {:ok, payload} = if size == 0, do: {:ok, ""}, else: :gen_tcp.recv(socket, size, 2_000)
    {type, payload}
  end

  test "channels are renewed before they grow old", ctx do
    opts = pool(ctx, "127.0.0.1:#{serve()}", max_age_ms: 200)
    full(opts)
    before = MapSet.new(refs(opts))

    eventually(fn ->
      assert {:ok, _} = Runtime.lookup_route("t", "web", opts)
      MapSet.disjoint?(before, MapSet.new(refs(opts)))
    end)
  end

  test "an explicit channel and another endpoint bypass the pool", ctx do
    opts = pool(ctx, "127.0.0.1:#{serve()}")
    full(opts)
    other = "127.0.0.1:#{serve(id: :other)}"
    {:ok, channel} = Runtime.connect([endpoint: other], 2_000)
    for _ <- 1..5, do: assert({:ok, _} = Runtime.lookup_route("t", "web", [channel: channel] ++ opts))
    assert length(Enum.uniq(ports())) == 1

    # A caller credential still needs a verified channel, even on loopback.
    assert {:error, :tls_required} = Runtime.verify_caller("valid", [channel: channel] ++ opts)
    assert ports() == []
    GRPC.Stub.disconnect(channel)

    # A pool never serves an endpoint that it was not started for.
    for _ <- 1..2, do: assert({:ok, _} = Runtime.lookup_route("t", "web", [endpoint: other] ++ opts))
    assert length(Enum.uniq(ports())) == 2
  end

  test "a plaintext channel to a remote host never carries a credential", ctx do
    opts = pool(ctx, "127.0.0.2:#{serve(ip: {127, 0, 0, 2})}")
    full(opts)
    assert {:ok, _} = Runtime.lookup_route("t", "web", opts)
    assert length(ports()) == 1
    assert {:error, :tls_required} = Runtime.verify_caller("valid", opts)

    assert {:error, :tls_required} =
             Runtime.lookup_route("t", "web", Keyword.put(opts, :auth_token, "service"))

    # A CA that the caller names later does not secure the open channel.
    ca = Path.join(ctx.tmp_dir, "ca.pem")
    write_ca(ca, :public_key.pkix_test_root_cert(~c"Mesh Test CA", @curve))
    assert {:error, :unavailable} = Runtime.verify_caller("valid", [tls_ca_file: ca] ++ opts)
    assert ports() == []
    assert {:ok, _} = Runtime.verify_caller("valid", [allow_insecure_local: true] ++ opts)
  end

  @tag capture_log: true
  test "pooled channels use mutual TLS and read the files on each attempt", ctx do
    root = :public_key.pkix_test_root_cert(~c"Mesh Test CA", @curve)
    server = issue(root, "localhost")
    client = issue(root, "mesh.example.test")
    file = &Path.join(ctx.tmp_dir, &1)
    write_ca(file.("ca.pem"), :public_key.pkix_test_root_cert(~c"Old CA", @curve))
    write_pem(file.("tls.crt"), {:Certificate, client.cert, :not_encrypted})
    write_pem(file.("tls.key"), Tuple.insert_at(client.key, 2, :not_encrypted))

    port =
      serve(
        scheme: :https,
        transport: [
          cert: server.cert,
          key: server.key,
          cacerts: [root.cert],
          verify: :verify_peer,
          fail_if_no_peer_cert: true,
          log_level: :none
        ]
      )

    opts =
      pool(ctx, "localhost:#{port}",
        max_age_ms: 3_000,
        tls_ca_file: file.("ca.pem"),
        tls_cert_file: file.("tls.crt"),
        tls_key_file: file.("tls.key")
      )

    tls = [tls_ca_file: file.("ca.pem"), tls_cert_file: file.("tls.crt"), tls_key_file: file.("tls.key")]
    assert {:error, :unavailable} = Runtime.verify_caller("valid", tls ++ opts)
    assert channels(opts) == []

    write_ca(file.("ca.pem"), root)
    :ssl.clear_pem_cache()
    full(opts)
    for _ <- 1..30, do: assert({:ok, _} = Runtime.verify_caller("valid", tls ++ opts))
    # A renewal can fall between the calls.
    assert length(Enum.uniq(ports())) in 3..6

    for ch <- channels(opts) do
      assert ch.scheme == "https"
      assert ch.cred.ssl[:verify] == :verify_peer
    end

    # A server that no longer verifies loses its open channels too.
    write_ca(file.("ca.pem"), :public_key.pkix_test_root_cert(~c"New CA", @curve))
    :ssl.clear_pem_cache()
    eventually(fn -> channels(opts) == [] end)
    assert {:error, :unavailable} = Runtime.verify_caller("valid", tls ++ opts)
  end

  test "a stop closes every connection", ctx do
    opts = pool(ctx, "127.0.0.1:#{serve()}")
    full(opts)
    monitors = for ch <- channels(opts), do: Process.monitor(ch.adapter_payload.conn_pid)
    :ok = stop_supervised(Pool)
    for ref <- monitors, do: assert_receive({:DOWN, ^ref, :process, _, _}, 1_000)
    # Without its pool the adapter opens a connection for the call.
    assert {:ok, _} = Runtime.verify_caller("valid", opts)
  end

  test "the supervisor starts the pool only for the gRPC runtime", ctx do
    children = fn runtime ->
      {:ok, config} = Config.validate(%{adapters: %{runtime: runtime}})
      {:ok, {_, children}} = Mesh.Supervisor.init(config: config, runtime_pool: ctx.test)
      children
    end

    grpc = children.(%{transport: :grpc, endpoint: "127.0.0.1:1"})
    # A rest_for_one restart of the last child stops no other child.
    assert %{id: Pool, start: {Pool, :start_link, [rpc]}} = List.last(grpc)
    assert rpc[:name] == ctx.test and rpc[:endpoint] == "127.0.0.1:1"
    refute Enum.any?(children.(%{transport: :stub}), &(&1.id == Pool))
  end

  defp issue(root, name) do
    san = {:Extension, {2, 5, 29, 17}, false, [dNSName: String.to_charlist(name)]}
    leaf = :public_key.pkix_test_data(%{root: root, peer: [extensions: [san]] ++ @curve})
    %{cert: leaf[:cert], key: leaf[:key]}
  end

  defp write_ca(path, root), do: write_pem(path, {:Certificate, root.cert, :not_encrypted})
  defp write_pem(path, entry), do: File.write!(path, :public_key.pem_encode([entry]))
end
