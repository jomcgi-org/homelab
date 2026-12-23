defmodule Mesh.SupervisionIsolationTest do
  use ExUnit.Case, async: true
  import Mesh.TestSupport
  alias Mesh.{Audit, AuditSup, Cluster, Keys, OptInSup, Policy, PolicyStore, Session, SessionSup}

  test "rest_for_one places audit and all extensions downstream of actor ownership" do
    %{opts: opts} = mesh(__MODULE__)
    assert {:ok, {%{strategy: :rest_for_one}, children}} = Mesh.Supervisor.init(opts)

    assert [PolicyStore, :mesh_pg, Keys, Policy, Cluster, SessionSup, AuditSup, OptInSup | _] =
             Enum.map(children, & &1.id)
  end

  test "audit worker restarts leave the same session and unacked messages alive" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__)
    {:ok, pid} = SessionSup.attach(b, opts)
    {:ok, %{msg_id: id}} = Session.notify(a, "b", "buffered", opts)
    sessions = Process.whereis(opts[:sessions])
    audit = Process.whereis(opts[:audit_server])
    ref = Process.monitor(audit)
    Process.exit(audit, :kill)
    assert_receive {:DOWN, ^ref, :process, ^audit, :killed}
    # This call waits for AuditSup to finish the child's restart.
    assert [{Audit, replacement, :worker, _}] = Supervisor.which_children(opts[:audit_sup])
    assert is_pid(replacement) and replacement != audit
    assert Process.whereis(opts[:sessions]) == sessions
    assert {:ok, ^pid} = SessionSup.owner(b, opts)
    assert {:ok, [%{msg_id: ^id, payload: "buffered"}]} = Session.mesh_inbox(pid)
  end

  test "sink outage blocks policy changes and explain while live calls continue" do
    %{opts: opts, admin: admin} = mesh(__MODULE__)
    for token <- ~w(a b), do: assert(request(opts, token, "attach") == 200)
    sessions = Process.whereis(opts[:sessions])
    :ok = Audit.set_sink_status(:down, opts[:audit_server])

    assert {:error, :audit_unavailable} =
             Policy.reload(%{policy() | version: 2}, server: opts[:policy])

    assert {:error, :audit_unavailable} = Policy.explain(admin, "t", "client", "reviewer", opts)
    assert Policy.version(opts) == 1
    assert request(opts, "a", "notify", %{target: "b", payload: "still live"}) == 200
    assert request(opts, "b", "mesh_inbox") == 200
    assert Process.whereis(opts[:sessions]) == sessions
    :ok = Audit.set_sink_status(:up, opts[:audit_server])
    assert {:ok, %{version: 2}} = Policy.reload(%{policy() | version: 2}, server: opts[:policy])
  end
end
