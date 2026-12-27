defmodule Mesh.DurableStoresTest do
  use ExUnit.Case, async: false
  import Mesh.TestSupport
  alias Mesh.{Config, RouteSync, Session, SessionSup}
  alias Mesh.Ingress.Hostname
  alias Mesh.Store.{Mailbox, PgWire, Route, Snapshot}

  @tag :tmp_dir
  test "durable startup requires a persistent reply key even on a standalone VM", %{tmp_dir: dir} do
    for key <- ~w(MESH_REPLY_KEYS_FILE MESH_REPLY_KEY) do
      old = System.get_env(key)
      System.delete_env(key)
      on_exit(fn -> if old, do: System.put_env(key, old), else: System.delete_env(key) end)
    end

    refute Node.alive?()
    first = start_supervised!({Mesh.Keys, name: nil}, id: :first_keys)
    second = start_supervised!({Mesh.Keys, name: nil}, id: :second_keys)
    assert {_, <<_::256>> = seed} = Mesh.Keys.current_key(:reply_token, first)
    refute elem(Mesh.Keys.current_key(:reply_token, second), 1) == seed

    assert {:stop, :missing_shared_reply_key} = Mesh.Keys.init(require_shared_reply_key: true)
    assert {:ok, _} =
             Mesh.Keys.init(require_shared_reply_key: true, reply_key: {"test", :crypto.strong_rand_bytes(32)})

    {:ok, config} =
      Config.validate(%{
        adapters: %{mailbox_store: %{backend: :disk, data_dir: dir}},
        http: %{enabled: false}
      })

    opts = Mesh.Supervisor.names(__MODULE__) ++ [config: config]
    assert {:error, reason} = start_supervised({Mesh.Supervisor, opts})
    assert inspect(reason) =~ "missing_shared_reply_key"
  end

  @tag :tmp_dir
  test "a paused disk writer stays fenced and a crashed writer releases its lock", %{tmp_dir: dir} do
    params = [name: nil, backend: :disk, data_dir: dir]
    mailbox = start_supervised!({Mailbox, params})
    routes = start_supervised!({Route, params})
    assert :ok = Mailbox.save("t", "uid", %{}, server: mailbox)
    [file] =
      Path.wildcard(Path.join(dir, "mailboxes/*"))
      |> Enum.reject(&String.ends_with?(&1, ".lock"))
    {:ok, saved} = Mailbox.load("t", "uid", server: mailbox)
    route = %{route_id: "recovered", tenant_id: "t"}
    assert :ok = Route.put_route(route, server: routes)

    for {path, write} <- [
          {file, fn -> Mailbox.save("t", "uid", saved, server: mailbox) end},
          {Path.join(dir, "routes.bin"), fn -> Route.retire_route(route.route_id, server: routes) end}
        ] do
      original = File.read!(path)
      File.write!(path <> ".tmp", "unrelated")
      {writer, ref} = pause_writer(path)
      lock = path <> ".lock"
      inode = File.stat!(lock).inode
      File.write!(lock, "#{System.pid()}:#{System.system_time(:millisecond) - 60_000}\n")
      File.touch!(lock, System.system_time(:second) - 60)
      assert {:error, :busy} = write.()
      assert File.read!(path) == original
      assert File.stat!(lock).inode == inode

      Process.exit(writer, :kill)
      assert_receive {:DOWN, ^ref, :process, ^writer, :killed}, 1_000
      assert :ok = retry_busy(write, 100)
      assert File.stat!(lock).inode == inode
      assert File.read!(path <> ".tmp") == "unrelated"
      assert Path.wildcard(path <> ".tmp.*") == []
    end

    assert {:ok, %{revision: 2}} = Mailbox.load("t", "uid", server: mailbox)
    assert {:ok, %{routes: [], retired: ["recovered"]}} = Route.load_all(server: routes)
    assert :ok = Mailbox.delete("t", "uid", server: mailbox)
  end

  defp pause_writer(path) do
    parent = self()

    {pid, ref} =
      spawn_monitor(fn ->
        Snapshot.locked(path, fn ->
          {:ok, snapshot} = Snapshot.read(path)
          send(parent, {:locked, self()})

          receive do
            :resume -> Snapshot.write(path, snapshot)
          after
            10_000 -> :timeout
          end
        end)
      end)

    on_exit(fn -> Process.exit(pid, :kill) end)
    assert_receive {:locked, ^pid}, 2_000
    {pid, ref}
  end

  # The port sees EOF asynchronously after its BEAM owner dies.
  defp retry_busy(write, attempts) do
    case write.() do
      {:error, :busy} when attempts > 0 ->
        Process.sleep(10)
        retry_busy(write, attempts - 1)

      result ->
        result
    end
  end

  @tag :tmp_dir
  test "disk restores mailboxes, reply fences, grants and denies across tree restarts", %{
    tmp_dir: dir
  } do
    exercise(%{backend: :disk, data_dir: dir})
  end

  if !System.get_env("POSTGRES_BIN_DIR") && !System.get_env("HEX_OFFLINE"),
    do: @tag(skip: "requires POSTGRES_BIN_DIR from the embedded PostgreSQL target")

  test "PostgreSQL 16 restores mailboxes, reply fences, grants and denies across tree restarts" do
    {dsn, password_dsn} = postgres()
    assert {:ok, authenticated} = PgWire.connect(password_dsn)
    assert :ok = PgWire.close(authenticated)
    assert {:ok, socket} = PgWire.connect(dsn)

    try do
      value = "reviewer's \\ mail — λ"
      sql = "SELECT #{PgWire.quote_literal(value)}, NULL, ''"
      assert {:ok, [[^value, nil, ""]]} = PgWire.query(socket, sql)
      assert {:error, {:postgres, "22012"}} = PgWire.query(socket, "SELECT 1/0")
      assert {:ok, [["16" <> _]]} = PgWire.query(socket, "SHOW server_version")
      assert {:ok, []} = PgWire.query(socket, "")
    after
      PgWire.close(socket)
    end

    env = "MESH_STORE_TEST_DSN"
    System.put_env(env, dsn)
    on_exit(fn -> System.delete_env(env) end)
    exercise(%{backend: :postgres, dsn_env: env})
  end

  defp exercise(store) do
    {:ok, config} =
      Config.validate(%{
        adapters: %{mailbox_store: store, route_store: store},
        http: %{enabled: false},
        wedges: %{ingress: %{enabled: store.backend == :postgres, auth_host: "auth.example.net"}}
      })

    opts =
      Mesh.Supervisor.names(__MODULE__) ++
        [config: config, initial_policy: policy(), reply_key: {"test", :crypto.strong_rand_bytes(32)}]

    a = principal("a", "client")
    b = principal("b", "reviewer")
    start_supervised!({Mesh.Supervisor, opts})
    assert {:ok, origin} = SessionSup.attach(a, opts)
    assert {:ok, recipient} = SessionSup.attach(b, [session_epoch: 7] ++ opts)
    assert {:ok, %{route_id: exposed}} = Session.expose(recipient, %{endpoint: "local"})
    assert {:ok, %{msg_id: acked}} = Session.notify(a, "b", "old", opts)
    assert {:ok, %{msg_id: kept}} = Session.notify(a, "b", "keep", opts)
    assert {:ok, %{ask_id: first}} = Session.ask(origin, a, "b", "first", opts)
    assert {:ok, %{ask_id: second}} = Session.ask(origin, a, "b", "second", opts)
    assert {:ok, [_, _, %{reply_to: used}, %{reply_to: open}]} = Session.mesh_inbox(recipient)
    assert {:ok, :accepted} = Session.reply(b, used, "done", opts)
    assert {:ok, 1} = Session.ack(origin, first)
    assert {:ok, 1} = Session.ack(recipient, acked)

    live = grant("t", opts)
    deleted = grant("t", opts)
    revoked = grant("t", opts)
    killed = grant("other", opts)
    assert :ok = RouteSync.delete_route(deleted.route_id, opts)
    assert {:ok, _} = RouteSync.revoke_route("t", revoked.route_id, opts)
    assert {:ok, _} = RouteSync.revoke_principal("t", "blocked", opts)
    assert {:ok, version} = RouteSync.kill_tenant("other", opts)

    assert :ok = Mailbox.save("t'\\λ", "uid", %{pending: %{}}, opts)
    assert :not_found = Mailbox.load("other", "uid", opts)
    restart(opts)
    assert {:ok, %{pending: %{}}} = Mailbox.load("t'\\λ", "uid", opts)
    assert :ok = Mailbox.delete("t'\\λ", "uid", opts)
    assert {:ok, origin} = SessionSup.attach(a, opts)
    assert {:error, :stale_epoch} = SessionSup.attach(b, [session_epoch: 6] ++ opts)
    assert {:ok, recipient} = SessionSup.attach(b, [session_epoch: 7] ++ opts)
    assert {:ok, %{session_epoch: 7}} = Session.info(recipient)
    assert {:ok, %{endpoint: "local"}} = Session.route(recipient, exposed, a, opts)

    assert {:ok, [%{msg_id: ^kept}, %{reply_to: ^used}, %{reply_to: ^open}]} =
             Session.mesh_inbox(recipient)

    # MESH-9 consumption survives acknowledgement of the reply itself.
    assert {:ok, :replayed} = Session.reply(b, used, "done", opts)
    assert {:error, :not_found} = Session.reply(b, used, "changed", opts)
    assert {:ok, []} = Session.mesh_inbox(origin)
    assert {:ok, :accepted} = Session.reply(b, open, "later", opts)
    assert {:ok, [%{msg_id: ^second, payload: "later"}]} = Session.mesh_inbox(origin)

    assert {:ok, found} = RouteSync.lookup_route(live.route_id, opts)
    assert found.hostname == live.hostname
    assert found.route_epoch == live.route_epoch + 1
    assert {:error, :not_found} = RouteSync.lookup_route(deleted.route_id, opts)
    assert {:error, :revoked} = RouteSync.lookup_route(revoked.route_id, opts)
    assert {:error, :revoked} = RouteSync.lookup_route(killed.route_id, [tenant_id: "other"] ++ opts)
    assert RouteSync.revoked?("t", live.route_id, "blocked", opts)
    assert {:ok, saved} = Route.load_all(opts)
    assert Enum.sort(saved.retired) == Enum.sort([deleted.route_id, revoked.route_id])

    for route <- [deleted, revoked] do
      assert {:error, :route_id_reused} = RouteSync.put_route(%{route | route_epoch: 2}, opts)
    end

    assert {:error, :revoked} =
             RouteSync.put_route(%{killed | route_epoch: 2, revocation_version: version}, opts)

    assert {:ok, next} = RouteSync.kill_tenant("another", opts)
    assert next > version
    restart(opts)
    assert :not_found = Mailbox.load("t'\\λ", "uid", opts)
    assert {:ok, _} = SessionSup.attach(a, opts)
    assert {:ok, :replayed} = Session.reply(b, open, "later", opts)
    assert {:error, :not_found} = Session.reply(b, open, "other", opts)
    assert {:error, :revoked} = RouteSync.lookup_route(killed.route_id, [tenant_id: "other"] ++ opts)
    stop_supervised!(Mesh.Supervisor)
    exercise_fences(store)
  end

  defp exercise_fences(store) do
    params = [name: nil] ++ Map.to_list(store)
    first = start_supervised!({Mailbox, params})
    primary = start_supervised!({Route, params})
    opts = [mailbox_store: first, route_store: primary]

    other =
      case store do
        %{dsn_env: env} -> [backend: :postgres, dsn_fn: fn -> System.fetch_env!(env) end]
        disk -> Map.to_list(disk)
      end

    second = start_supervised!({Mailbox, [name: nil] ++ other}, id: :another_mailbox)
    routes = start_supervised!({Route, [name: nil] ++ other}, id: :another_route_store)

    initial = %{session_epoch: 9, inbox: ["pending"]}
    assert :ok = Mailbox.save("t", "shared", initial, opts)
    assert {:ok, saved} = Mailbox.load("t", "shared", server: second)
    assert :ok = Mailbox.save("t", "shared", %{saved | inbox: []}, opts)
    assert {:error, :stale_revision} = Mailbox.save("t", "shared", saved, server: second)
    assert {:ok, %{inbox: []} = current} = Mailbox.load("t", "shared", server: second)
    assert {:error, :stale_epoch} = Mailbox.save("t", "shared", %{current | session_epoch: 8}, opts)

    results =
      for {server, writer} <- [{first, 1}, {second, 2}] do
        Task.async(fn ->
          Mailbox.save("t", "shared", Map.put(current, :writer, writer), server: server)
        end)
      end
      |> Enum.map(&Task.await/1)

    assert Enum.count(results, &(&1 == :ok)) == 1
    assert {:ok, %{revision: 3}} = Mailbox.load("t", "shared", opts)

    grant = %{route_id: "fenced", tenant_id: "t", route_epoch: 3, revocation_version: 7}
    assert :ok = Route.put_route(grant, opts)
    assert {:error, :stale_route_epoch} = Route.put_route(%{grant | route_epoch: 2}, server: routes)
    assert {:error, :revoked} =
             Route.put_route(%{grant | route_epoch: 4, revocation_version: 6}, server: routes)

    key = {:route, "fenced"}
    deny = %{tenant_id: "t", revocation_version: 8, expires_at_ms: 999}
    assert {:error, :stale_version} =
             Route.put_tombstone(key, %{deny | revocation_version: 6}, server: routes)
    assert :ok = Route.put_tombstone(key, deny, opts)
    assert {:error, :stale_version} =
             Route.put_tombstone(key, %{deny | revocation_version: 7}, server: routes)
    assert {:error, :route_id_reused} =
             Route.put_route(%{grant | route_epoch: 4}, server: routes)
    assert {:ok, loaded} = Route.load_all(server: routes)
    assert {key, deny} in loaded.tombstones
    refute Enum.any?(loaded.routes, &(&1.route_id == "fenced"))
    exercise_aliases(primary, routes)
  end

  # Two writers of one store. Only an explicit rebind moves or revives an alias.
  defp exercise_aliases(first, second) do
    put = fn route, server -> Route.put_route(route, server: server) end

    bound = %{
      route_id: "preview",
      tenant_id: "t",
      owner_actor_uid: "uid-a",
      route_kind: :named,
      rebind_generation: 0,
      route_epoch: 1,
      revocation_version: 3
    }

    assert :ok = put.(bound, first)
    takeover = %{bound | owner_actor_uid: "uid-b", route_epoch: 2, revocation_version: 4}
    assert {:error, :route_id_reused} = put.(takeover, second)
    assert {:error, :route_id_reused} = put.(%{takeover | tenant_id: "stranger", rebind_generation: 1}, second)

    # Concurrent rebinds of two writers have one winner.
    results =
      for {server, uid} <- [{first, "uid-b"}, {second, "uid-c"}] do
        Task.async(fn ->
          moved = %{takeover | owner_actor_uid: uid, rebind_generation: 1}
          retry_busy(fn -> put.(moved, server) end, 100)
        end)
      end
      |> Enum.map(&Task.await/1)

    assert Enum.sort(results) == [:ok, {:error, :route_id_reused}]
    assert {:error, :route_id_reused} = put.(%{bound | route_epoch: 9, revocation_version: 9}, first)

    # A writer that saw only generation 0 cannot retire generation 1.
    key = {:route, "preview"}

    deny = %{
      kind: :route,
      route_id: "preview",
      tenant_id: "t",
      revocation_version: 5,
      expires_at_ms: 999,
      route_kind: :named,
      rebind_generation: 0,
      route_epoch: 1
    }

    assert {:error, :stale_route_epoch} = Route.put_tombstone(key, deny, server: second)
    assert {:ok, loaded} = Route.load_all(server: first)
    assert %{rebind_generation: 1} = live = Enum.find(loaded.routes, &(&1.route_id == "preview"))
    refute "preview" in loaded.retired

    # Neither can a caller that names another owner or generation.
    deny = %{deny | rebind_generation: 1, route_epoch: 1}
    fenced = &Route.put_tombstone(key, deny, [server: second] ++ &1)
    assert {:error, :not_found} = fenced.(expected_owner_uid: "uid-a", expected_rebind_generation: 1)

    assert {:error, :stale_route_epoch} =
             fenced.(expected_owner_uid: live.owner_actor_uid, expected_rebind_generation: 0)

    assert :ok = fenced.(expected_owner_uid: live.owner_actor_uid, expected_rebind_generation: 1)
    assert {:error, :stale_route_epoch} = fenced.(expected_rebind_generation: 0)
    assert {:ok, loaded} = Route.load_all(server: first)
    assert "preview" in loaded.retired
    assert {_, %{rebind_generation: 1, route_epoch: 2}} = List.keyfind(loaded.tombstones, key, 0)

    revived = %{bound | rebind_generation: 2, route_epoch: 3, revocation_version: 6}

    for bad <- [
          %{revived | rebind_generation: 1},
          %{revived | route_epoch: 2},
          %{revived | revocation_version: 5},
          %{revived | tenant_id: "stranger"},
          Map.drop(revived, [:route_kind, :rebind_generation])
        ],
        do: assert({:error, :route_id_reused} = put.(bad, first))

    assert :ok = put.(revived, first)
    assert {:ok, loaded} = Route.load_all(server: second)
    refute "preview" in loaded.retired
    refute List.keymember?(loaded.tombstones, key, 0)
    assert revived in loaded.routes
    exercise_identity(first, second)
  end

  # The kind and the tenant of an ID are permanent, whatever version a deny has.
  defp exercise_identity(first, second) do
    deny = fn id, fields ->
      record = %{kind: :route, route_id: id, tenant_id: "t", revocation_version: 3, expires_at_ms: 999}
      Route.put_tombstone({:route, id}, Map.merge(record, fields), server: second)
    end

    saved = fn id ->
      {:ok, loaded} = Route.load_all(server: first)
      assert id in loaded.retired
      {_, record} = List.keyfind(loaded.tombstones, {:route, id}, 0, {nil, nil})
      record
    end

    named = %{route_kind: :named, rebind_generation: 5, route_epoch: 9, revocation_version: 50}
    route = %{tenant_id: "t", owner_actor_uid: "uid-a", route_epoch: 1, revocation_version: 1}
    hex = Hostname.mint_route_id()

    for id <- ["a-brave-otter", hex] do
      assert :ok = Route.put_route(Map.put(route, :route_id, id), server: first)
      # Live, then retired.
      assert {:error, :route_id_reused} = deny.(id, named)
      assert :ok = deny.(id, %{})
      before = saved.(id)

      for change <- [named, Map.put(named, :tenant_id, "other"), %{tenant_id: "other", revocation_version: 50}],
          do: assert({:error, :route_id_reused} = deny.(id, change))

      assert saved.(id) == before
      # A deny without a tenant keeps the known one.
      assert :ok = deny.(id, %{tenant_id: nil, revocation_version: 4})
      assert %{tenant_id: "t", revocation_version: 4} = saved.(id)

      takeover = Map.merge(route, %{route_id: id, route_kind: :named, rebind_generation: 6})
      takeover = %{takeover | route_epoch: 60, revocation_version: 60}
      assert {:error, :route_id_reused} = Route.put_route(takeover, server: second)
    end

    # A retirement from before kinds existed has no record. It is ephemeral.
    assert :ok = Route.retire_route("legacy", server: first)
    assert {:error, :route_id_reused} = deny.("legacy", named)
    assert saved.("legacy") == nil

    # An alias keeps its kind and its tenant too.
    name = Map.merge(route, %{route_id: "docs-ui", route_kind: :named, rebind_generation: 0})
    assert :ok = Route.put_route(name, server: first)
    assert {:error, :route_id_reused} = deny.("docs-ui", %{})
    retire = %{named | rebind_generation: 0, route_epoch: 1, revocation_version: 3}
    assert :ok = deny.("docs-ui", retire)

    for change <- [%{revocation_version: 50}, Map.put(named, :tenant_id, "other"), Map.put(named, :tenant_id, nil)],
        do: assert({:error, :route_id_reused} = deny.("docs-ui", change))

    assert %{tenant_id: "t", route_kind: :named, rebind_generation: 0} = saved.("docs-ui")

    # Two writers retired it at one version. The store keeps the highest fences.
    assert :ok = deny.("docs-ui", %{retire | rebind_generation: 2, route_epoch: 7})
    assert %{rebind_generation: 2, route_epoch: 7, revocation_version: 3} = saved.("docs-ui")
    assert {:error, :stale_route_epoch} = deny.("docs-ui", %{retire | revocation_version: 80})
    assert %{rebind_generation: 2, route_epoch: 7, revocation_version: 3} = saved.("docs-ui")
  end

  defp grant(tenant, opts) do
    route = %{tenant_id: tenant, shard: "a", route_id: Hostname.mint_route_id()}
    assert {:ok, saved} = RouteSync.put_route(route, opts)
    saved
  end

  defp restart(opts) do
    names = [:name, :sessions, :mailbox_store, :route_store, :route_sync, :metrics]
    pids = Enum.map(names, &Process.whereis(opts[&1]))
    assert Enum.all?(pids, &is_pid/1)
    stop_supervised!(Mesh.Supervisor)
    refute Enum.any?(pids, &Process.alive?/1)
    start_supervised!({Mesh.Supervisor, opts})
  end

  defp postgres do
    {path, 0} = System.cmd("mktemp", ["-d", "/tmp/mesh-pg.XXXXXXXX"])
    dir = String.trim(path)
    on_exit(fn -> File.rm_rf!(dir) end)
    bin = stage_postgres(dir)
    password = Base.url_encode64(:crypto.strong_rand_bytes(24), padding: false) <> ":@"
    File.write!(Path.join(dir, "password"), password <> "\n")
    {uid, 0} = System.cmd("id", ["-u"])

    # PostgreSQL refuses to run as root. Some remote executors run as root
    # and the unprivileged user cannot traverse the build workspace.
    prefix =
      if String.trim(uid) == "0" do
        {gid, 0} = System.cmd("id", ["-g", "nobody"])
        {_, 0} = System.cmd("chown", ["-R", "nobody", dir])
        ["setpriv", "--reuid=nobody", "--regid=#{String.trim(gid)}", "--clear-groups"]
      else
        []
      end

    run = fn name, args ->
      [exe | args] = prefix ++ [Path.join(bin, name) | args]
      {output, status} = System.cmd(exe, args, cd: dir, stderr_to_stdout: true)
      assert status == 0,
             "#{name}: #{output}\n#{inspect(File.read(Path.join(dir, "postgres.log")))}"
    end

    run.("initdb", [
      "-D", "data", "-U", "mesh", "--no-locale", "--encoding=UTF8", "--auth=trust",
      "--pwfile=password", "--no-sync", "-L", Path.join(dir, "pg/usr/share/postgresql/16")
    ])

    File.write!(Path.join(dir, "data/pg_hba.conf"), """
    host template1 mesh 127.0.0.1/32 password
    host postgres mesh 127.0.0.1/32 trust
    """)

    {:ok, listener} = :gen_tcp.listen(0, ip: {127, 0, 0, 1}, active: false)
    {:ok, port} = :inet.port(listener)
    :ok = :gen_tcp.close(listener)

    on_exit(fn ->
      if File.exists?(Path.join(dir, "data/postmaster.pid")),
        do: run.("pg_ctl", ["-D", "data", "-w", "-m", "fast", "stop"])
    end)

    run.("pg_ctl", [
      "-D", "data", "-l", "postgres.log", "-w", "-t", "20",
      "-o", "-h 127.0.0.1 -p #{port} -k #{dir}", "start"
    ])

    {"postgres://mesh@127.0.0.1:#{port}/postgres",
     "postgres://mesh:#{URI.encode_www_form(password)}@127.0.0.1:#{port}/template1"}
  end

  defp stage_postgres(dir) do
    root = Path.expand("../../../../..", System.fetch_env!("POSTGRES_BIN_DIR"))
    local = Path.join(dir, "pg")
    sample = "usr/share/postgresql/16/postgresql.conf.sample"

    for file <- Path.wildcard(Path.join(root, "**/*")),
        relative = Path.relative_to(file, root),
        relative not in ["BUILD", "BUILD.bazel", "WORKSPACE", "WORKSPACE.bazel"] do
      dest = Path.join(local, relative)

      cond do
        File.dir?(file) ->
          File.mkdir_p!(dest)

        File.regular?(file) ->
          File.mkdir_p!(Path.dirname(dest))
          File.cp!(file, dest)

        true ->
          :ok
      end
    end

    # The packaged Debian sample may be a dangling link into /etc.
    unless File.exists?(Path.join(local, sample)),
      do: File.write!(Path.join(local, sample), "timezone = 'UTC'\nlog_timezone = 'UTC'\n")

    Path.join(local, "usr/lib/postgresql/16/bin")
  end
end
