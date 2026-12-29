defmodule Mesh.ClusterTlsTest do
  use ExUnit.Case, async: false
  alias Mesh.{Cluster, Config, Session, SessionSup}
  alias Mesh.Cluster.{DistTls, Drain, Spiffe}

  @id "spiffe://mesh.example/region/east/node-a"
  @west "spiffe://mesh.example/region/west/node-b"
  @key [key: {:namedCurve, :secp256r1}, digest: :sha256]
  @loopback {127, 0, 0, 1}

  setup do
    {:ok, _} = Application.ensure_all_started(:ssl)
    root = :public_key.pkix_test_root_cert(~c"Test CA", @key)

    dir =
      Path.join(
        System.tmp_dir!(),
        "mesh-tls-" <> Base.url_encode64(:crypto.strong_rand_bytes(12), padding: false)
      )

    File.mkdir!(dir)
    File.chmod!(dir, 0o700)
    # Keep CA files on disk until the suite ends so :ssl.clear_pem_cache/0
    # in other tests of the serial shard does not hit :enoent in :ssl_manager.
    ExUnit.after_suite(fn _ -> File.rm_rf!(dir) end)
    %{root: root, dir: dir}
  end

  test "a single SPIFFE SAN must match the trust domain, region and optional allowlist", %{
    root: root
  } do
    {verify, state} =
      Spiffe.verify_fun(trust_domain: "mesh.example", allowed_prefix: "/region/east/")

    cert = otp_cert(root, [@id, "https://example.org"])
    assert Spiffe.extract_spiffe_ids(cert) == [@id]

    assert {:ok, %{trust_domain: "mesh.example", path: "/region/east/node-a"}} =
             Spiffe.parse_spiffe_id(@id)

    assert {:valid, ^state} = verify.(cert, :valid_peer, state)
    assert {:valid, ^state} = verify.(cert, :valid, state)
    assert {:unknown, ^state} = verify.(cert, {:extension, :other}, state)
    assert {:fail, {:bad_cert, :cert_expired}} = verify.(cert, {:bad_cert, :cert_expired}, state)
    assert {:valid, _} = verify.(cert, :valid_peer, %{state | allowed_ids: [@id]})
    assert {:fail, _} = verify.(cert, :valid_peer, %{state | allowed_ids: [@west]})

    assert {:fail, _} = verify.(:public_key.pkix_decode_cert(root.cert, :otp), :valid_peer, state)

    for uris <- [
          [],
          [@west],
          [@id, @west],
          [@id, @id],
          ["spiffe://other.example/region/east/node-a"]
        ] do
      assert {:fail, _} = verify.(otp_cert(root, uris), :valid_peer, state)
    end

    for invalid <- [
          "https://mesh.example/a",
          "spiffe://user@mesh.example/a",
          @id <> "/../west",
          @id <> "?other",
          @id <> "%2f",
          @id <> "//b",
          @id <> "#fragment"
        ] do
      assert {:error, :invalid_spiffe_id} = Spiffe.parse_spiffe_id(invalid)
    end
  end

  test "distribution uses mutual TLS, a private epmd and ordered lease timers", ctx do
    {files, _} = write_identity(ctx, "server", @id)
    assert {:ok, opts} = DistTls.ssl_dist_opts(files)
    assert opts[:verify] == :verify_peer
    assert opts[:fail_if_no_peer_cert]
    assert opts[:versions] == [:"tlsv1.3", :"tlsv1.2"]
    assert {fun, %{allowed_prefix: "/region/east/"}} = opts[:verify_fun]
    assert fun == (&Spiffe.verify_peer/3)
    assert {:error, errors} = DistTls.ssl_dist_opts([])
    assert length(errors) == 5
    assert {:error, _} = DistTls.ssl_dist_opts(Keyword.put(files, :keyfile, files[:certfile]))
    assert {:error, _} = DistTls.ssl_dist_opts(Keyword.put(files, :data_region, "east/.."))

    path = Path.join(ctx.dir, "ssl.conf")
    assert :ok = DistTls.write_optfile(path, opts)
    assert [server: ^opts, client: client] = :ssl_dist_sup.consult(String.to_charlist(path))
    refute Keyword.has_key?(client, :fail_if_no_peer_cert)
    assert client[:verify_fun] == opts[:verify_fun]
    assert client[:verify] == :verify_peer

    env = DistTls.release_env(Config.default(), ssl_dist_optfile: path, epmd_port: 54321)
    assert env["ERL_CRASH_DUMP_BYTES"] == "0"
    assert env["ERL_EPMD_ADDRESS"] == "127.0.0.1"
    assert env["ERL_EPMD_PORT"] == "54321"

    assert_raise ArgumentError, fn ->
      DistTls.release_env(Config.default(), epmd_address: "0.0.0.0")
    end

    assert env["ERL_FLAGS"] =~ "-proto_dist inet_tls -ssl_dist_optfile #{path}"
    assert env["ERL_FLAGS"] =~ "-epmd_port 54321"
    assert env["ERL_FLAGS"] =~ "-kernel net_ticktime 10"
    assert :ok = DistTls.validate_timing(10_000, 20_000, 30_000)
    assert {:error, _} = DistTls.validate_timing(20_000, 20_000, 30_000)
    assert {:error, _} = DistTls.validate_timing(10_000, 30_000, 30_000)
  end

  test "a running listener serves the replacement leaf after clearing the PEM cache", ctx do
    {files, first} = write_identity(ctx, "shared", @id)
    {:ok, opts} = DistTls.ssl_dist_opts(files)
    {:ok, listener} = :ssl.listen(0, [ip: @loopback, active: false] ++ opts)
    on_exit(fn -> :ssl.close(listener) end)
    assert handshake(listener, opts) == first
    {^files, second} = write_identity(ctx, "shared", @id)
    refute first == second
    assert :ok = DistTls.reload_tls_certs()
    assert handshake(listener, opts) == second
  end

  test "membership reports local drain state and reconnect jitter stays bounded" do
    server = start_supervised!({Cluster, name: __MODULE__})
    assert Cluster.node_info(server) == %{node: node(), data_region: "local", draining: false}
    assert :ok = Cluster.set_draining(true, server)
    assert Cluster.draining?(server)
    assert :ok = Cluster.set_draining(false, server)
    refute Cluster.draining?(server)
    assert Cluster.reconnect_jitter_ms(1) == 1

    for _ <- 1..100 do
      assert Cluster.reconnect_jitter_ms(100) in 80..120
      assert Cluster.reconnect_jitter_ms(100, max_ms: 90) in 80..90
    end
  end

  test "drain stops admission and drains every session when no target is available" do
    %{opts: opts, a: a, b: b, c: c} = Mesh.TestSupport.mesh(__MODULE__, grace_ms: 10_000)

    pids =
      for actor <- [a, b] do
        assert {:ok, pid} = SessionSup.attach(actor, opts)
        pid
      end

    assert {:ok, %{handed_off: 0, failed: 2, target_nodes: []}} =
             Drain.drain([targets: []] ++ opts)

    assert Cluster.draining?(opts[:cluster])
    assert {:error, :unavailable} = SessionSup.attach(c, opts)
    for pid <- pids, do: assert({:ok, %{state: :draining}} = Session.info(pid))
  end

  test "a stalled session cannot block the others past the drain deadline" do
    %{opts: opts, a: a, b: b} = Mesh.TestSupport.mesh(__MODULE__, grace_ms: 10_000)
    assert {:ok, stalled} = SessionSup.attach(a, opts)
    assert {:ok, ready} = SessionSup.attach(b, opts)
    :ok = :sys.suspend(stalled)

    try do
      drain = Task.async(fn -> Drain.drain([targets: [], deadline_ms: 100] ++ opts) end)
      assert {:ok, %{handed_off: 0, failed: 2, target_nodes: []}} = Task.await(drain, 2_000)
      assert {:ok, %{state: :draining}} = Session.info(ready)
    after
      :sys.resume(stalled)
    end
  end

  @tag skip: if(is_nil(System.find_executable("epmd")), do: "epmd unavailable", else: false)
  test "TLS peers exclude draining nodes, disconnect region mismatches and use rotated PEMs",
       ctx do
    port = private_epmd()
    {a, _} = peer(ctx, "a", port)
    {b, name} = peer(ctx, "b", port)
    assert :ok = :peer.call(a, Cluster, :join_peer, [name])
    assert [^name] = :peer.call(a, Cluster, :peers, [])
    assert :ok = :peer.call(b, Cluster, :set_draining, [true])
    assert [] = :peer.call(a, Cluster, :peers, [])
    assert [] = :peer.call(a, Cluster, :peers, [[remote_server: Missing]])
    assert :ok = :peer.call(b, Cluster, :set_draining, [false])

    # A real west membership server cannot start with an east identity.
    assert {:stop, :insecure_distribution} = :peer.call(b, Cluster, :init, [[data_region: "west"]])

    # Simulate a peer reporting the wrong region after its TLS handshake.
    :peer.call(b, Code, :eval_string, [
      ~S|:sys.replace_state(Mesh.Cluster, fn state -> Map.put(state, :data_region, "west") end)|
    ])

    assert {:error, :region_mismatch} =
             :peer.call(a, Cluster, :join_peer, [name])

    :peer.call(b, Code, :eval_string, [
      ~S|:sys.replace_state(Mesh.Cluster, fn state -> Map.put(state, :data_region, "east") end)|
    ])

    refute name in :peer.call(a, Node, :list, [])

    # The same CA issues a west certificate. The TLS handshake must now fail
    # before the correctly configured east membership server can answer.
    write_identity(ctx, "b", @west)
    assert :ok = :peer.call(b, DistTls, :reload_tls_certs, [])
    assert {:error, :unreachable} = :peer.call(a, Cluster, :join_peer, [name])
    refute name in :peer.call(a, Node, :list, [])
    write_identity(ctx, "b", @id)
    assert :ok = :peer.call(b, DistTls, :reload_tls_certs, [])
    assert :ok = :peer.call(a, Cluster, :join_peer, [name])
  end

  @tag skip: if(is_nil(System.find_executable("epmd")), do: "epmd unavailable", else: false)
  test "drain assigns parked sessions round-robin to healthy TLS peers", ctx do
    port = private_epmd()
    {source, _} = peer(ctx, "source", port)
    {first, left} = peer(ctx, "first", port)
    {second, right} = peer(ctx, "second", port)

    for peer <- [source, first, second] do
      for spec <- [
            %{id: :mesh_pg, start: {:pg, :start_link, [:mesh_pg]}},
            SessionSup.child_spec(config: Config.default())
          ] do
        assert {:ok, _} = :peer.call(peer, Supervisor, :start_child, [:kernel_sup, spec])
      end
    end

    for name <- [left, right], do: assert(:ok = :peer.call(source, Cluster, :join_peer, [name]))

    for id <- ~w(one two three) do
      principal = Mesh.TestSupport.principal(id, "client")
      assert {:ok, pid} = :peer.call(source, SessionSup, :attach, [principal])
      assert :ok = :peer.call(source, Session, :park, [pid])
    end

    assert {:ok, %{handed_off: 3, failed: 0, target_nodes: [^left, ^right]}} =
             :peer.call(source, Drain, :drain, [[targets: [left, right]]])

    assert length(:peer.call(first, SessionSup, :local_sessions, [])) == 2
    assert length(:peer.call(second, SessionSup, :local_sessions, [])) == 1
  end

  defp issue(root, uris) do
    names = for uri <- uris, do: {:uniformResourceIdentifier, String.to_charlist(uri)}
    extensions = if names == [], do: [], else: [{:Extension, {2, 5, 29, 17}, false, names}]
    :public_key.pkix_test_data(%{root: root, peer: [extensions: extensions] ++ @key})
  end

  defp otp_cert(root, uris), do: :public_key.pkix_decode_cert(issue(root, uris)[:cert], :otp)

  defp write_identity(%{dir: dir, root: root}, name, id) do
    leaf = issue(root, [id])
    {type, key} = leaf[:key]

    files = [
      certfile: Path.join(dir, name <> ".crt"),
      keyfile: Path.join(dir, name <> ".key"),
      cacertfile: Path.join(dir, name <> ".ca"),
      trust_domain: "mesh.example",
      data_region: "east"
    ]

    for {file, tag, der} <- [
          {:certfile, :Certificate, leaf[:cert]},
          {:keyfile, type, key},
          {:cacertfile, :Certificate, root.cert}
        ] do
      File.write!(files[file], :public_key.pem_encode([{tag, der, :not_encrypted}]))
    end

    {files, leaf[:cert]}
  end

  defp handshake(listener, opts) do
    {:ok, {_, port}} = :ssl.sockname(listener)

    server =
      Task.async(fn ->
        {:ok, socket} = :ssl.transport_accept(listener, 5_000)
        {:ok, socket} = :ssl.handshake(socket, 5_000)
        :ssl.send(socket, "ok")
        :ssl.close(socket)
      end)

    client =
      [server_name_indication: :disable, active: false, mode: :binary] ++
        Keyword.delete(opts, :fail_if_no_peer_cert)

    {:ok, socket} = :ssl.connect(@loopback, port, client, 5_000)
    {:ok, der} = :ssl.peercert(socket)
    assert {:ok, "ok"} = :ssl.recv(socket, 2, 5_000)
    :ssl.close(socket)
    Task.await(server)
    der
  end

  defp private_epmd do
    {:ok, socket} = :gen_tcp.listen(0, ip: @loopback)
    {:ok, port} = :inet.port(socket)
    :gen_tcp.close(socket)
    epmd = System.find_executable("epmd")
    args = ["-port", Integer.to_string(port), "-address", "127.0.0.1"]
    {_, 0} = System.cmd(epmd, args ++ ["-daemon"])
    on_exit(fn -> stop_epmd(epmd, args, 50) end)
    port
  end

  # A stdio peer may still be unregistering when :peer.stop/1 returns.
  defp stop_epmd(epmd, args, attempts) do
    case System.cmd(epmd, args ++ ["-kill"], stderr_to_stdout: true) do
      {"Killed" <> _, 0} ->
        :ok

      _ when attempts > 0 ->
        Process.sleep(20)
        stop_epmd(epmd, args, attempts - 1)

      {error, _} ->
        flunk("private epmd did not stop: #{error}")
    end
  end

  defp peer(ctx, name, port) do
    {files, _} = write_identity(ctx, name, @id)
    {:ok, opts} = DistTls.ssl_dist_opts(files)
    path = Path.join(ctx.dir, name <> ".conf")
    :ok = DistTls.write_optfile(path, opts)
    env = DistTls.release_env(Config.default(), ssl_dist_optfile: path, epmd_port: port)
    env = Map.put(env, "HOME", ctx.dir)

    args =
      ~w(+S 2:2 -kernel connect_all false inet_dist_use_interface {127,0,0,1} -pa)c ++
        [:filename.dirname(:code.which(Application)), :filename.dirname(:code.which(Cluster))]

    {:ok, peer, node} =
      :peer.start(%{
        name: :peer.random_name(String.to_charlist(name)),
        host: ~c"127.0.0.1",
        longnames: true,
        connection: :standard_io,
        args: args,
        env: for({k, v} <- env, do: {String.to_charlist(k), String.to_charlist(v)})
      })

    on_exit(fn -> if Process.alive?(peer), do: :peer.stop(peer) end)
    {:ok, _} = :peer.call(peer, Application, :ensure_all_started, [:elixir])
    {:ok, _} = :peer.call(peer, Application, :ensure_all_started, [:ssl])
    start_cluster(peer, Cluster, "east")
    {peer, node}
  end

  defp start_cluster(peer, server, region) do
    assert {:ok, _} =
             :peer.call(peer, GenServer, :start, [Cluster, [data_region: region], [name: server]])
  end
end
