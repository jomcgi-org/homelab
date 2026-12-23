defmodule Mesh.AuditTest do
  use ExUnit.Case, async: true
  alias Mesh.{Audit, AuditSup}

  test "MESH-11 allows only scalar opaque IDs and the policy version" do
    server = start_supervised!({Audit, name: nil})

    event = %{
      "tenant_id" => "t_01",
      "email" => "person@example.org",
      "ip_address" => "127.0.0.1",
      "phone" => "555",
      "payload" => %{text: "secret"},
      "extra" => [%{name: "person"}],
      actor_id: "a-2",
      email: "test",
      name: "person",
      ip: "127.0.0.1",
      username: "j",
      phone: 1234,
      payload: "private",
      policy_version: 8,
      action: :admin,
      session_id: %{name: "hidden"},
      request_id: "person@example.org",
      trace_id: "127.0.0.1"
    }

    assert :ok = Audit.record(:notify, event, server: server)
    assert [entry] = Audit.recent_events(server)
    assert %DateTime{} = entry.recorded_at

    assert Map.delete(entry, :recorded_at) == %{
             tenant_id: "t_01",
             actor_id: "a-2",
             action: :notify,
             policy_version: 8
           }
  end

  test "MESH-12 fails closed for admin and keeps a bounded spool of live events during outage" do
    audit = start_supervised!({Audit, name: nil, capacity: 2})
    assert :ok = Audit.set_sink_status(:down, audit)

    for action <- [:policy_reload, :explain, :admin] do
      assert {:error, :audit_unavailable} = Audit.record(action, %{}, server: audit)
    end

    assert [] = Audit.recent_events(audit)

    for action <- [:notify, :ask, :reply] do
      assert :ok = Audit.record(action, %{}, server: audit)
    end

    assert [%{action: :ask}, %{action: :reply}] = Audit.recent_events(audit)
    assert :ok = Audit.set_sink_status(:up, audit)
    assert :ok = Audit.record(:admin, %{}, server: audit)
    assert [%{action: :reply}, %{action: :admin}] = Audit.recent_events(audit)
    assert :ok = Audit.clear(audit)
    assert [] = Audit.recent_events(audit)
  end

  test "MESH-12 handles a missing process, a dead pid and an unresponsive sink" do
    dead = start_supervised!({Audit, name: nil})
    stop_supervised!(Audit)
    stuck = start_supervised!({Audit, name: nil})
    :sys.suspend(stuck)

    try do
      for server <- [:absent_mesh_audit, dead, stuck] do
        assert :ok = Audit.record(:notify, %{}, server: server)
        assert {:error, :audit_unavailable} = Audit.record(:policy_reload, %{}, server: server)
      end
    after
      :sys.resume(stuck)
    end
  end

  test "MESH-12 repeated worker crashes stay under the original audit supervisor" do
    sup = start_supervised!({AuditSup, name: nil, audit_name: :mesh_crashing_audit})

    for _ <- 1..8 do
      worker = Process.whereis(:mesh_crashing_audit)
      ref = Process.monitor(worker)
      Process.exit(worker, :kill)
      assert_receive {:DOWN, ^ref, :process, ^worker, :killed}, 1_000
      assert :ok = await_restart(sup, worker, 100)
    end
  end

  defp await_restart(_, _, 0), do: flunk("audit worker did not restart")

  defp await_restart(sup, worker, tries) do
    case Supervisor.which_children(sup) do
      [{Audit, pid, :worker, _}] when is_pid(pid) and pid != worker ->
        :ok

      _ ->
        Process.sleep(5)
        await_restart(sup, worker, tries - 1)
    end
  end
end
