defmodule Mesh.DurableStoresTest do
  use ExUnit.Case, async: false
  import Mesh.TestSupport
  alias Mesh.{Config, RouteSync, Session, SessionSup}
  alias Mesh.Ingress.Hostname
  alias Mesh.Store.{Mailbox, PgWire, Route}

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

    exercise(%{backend: :postgres, dsn: dsn})
  end

  defp exercise(store) do
    {:ok, config} =
      Config.validate(%{
        adapters: %{mailbox_store: store, route_store: store},
        http: %{enabled: false},
        wedges: %{ingress: %{enabled: store.backend == :postgres}}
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
    assert {:ok, recipient} = SessionSup.attach(b, opts)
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
    assert found.route_epoch == live.route_epoch
    assert {:error, :not_found} = RouteSync.lookup_route(deleted.route_id, opts)
    assert {:error, :revoked} = RouteSync.lookup_route(revoked.route_id, opts)
    assert {:error, :revoked} = RouteSync.lookup_route(killed.route_id, opts)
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
    assert {:error, :revoked} = RouteSync.lookup_route(killed.route_id, opts)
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
