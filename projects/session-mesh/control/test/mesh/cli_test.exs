defmodule Mesh.CLITest do
  use ExUnit.Case, async: true
  import Mesh.TestSupport
  alias Mesh.{Adapter.Stub, Audit, CLI, SessionSup}

  test "explain uses a verified tenant admin and the live principal or runtime route" do
    %{opts: opts, a: a, b: b} = mesh(__MODULE__)
    start_supervised!({Mesh.RouteSync, name: opts[:route_sync], route_table: opts[:route_table]})
    {:ok, _} = SessionSup.attach(a, opts)
    {:ok, owner} = SessionSup.attach(b, opts)
    {:ok, %{route_id: route}} = Mesh.Session.expose(owner, %{endpoint: "web"})
    Stub.put_route(opts[:stub], "t", "web", %{tenant_id: "t", zone: "reviewer"})
    opts = Keyword.put(opts, :credential, "admin")

    assert {:ok, %{decisions: %{ask: :allow}, policy_version: 1}} =
             CLI.run(~w(explain --tenant t a b), opts)

    assert {:ok, %{decisions: %{route: :allow}}} =
             CLI.run(~w(explain --tenant t a route:web), opts)

    assert {:ok, %{decisions: %{route: :allow}}} =
             CLI.run(~w(explain --tenant t a) ++ [route], opts)

    assert {:ok, %{decisions: %{notify: {:deny, :default_deny}}}} =
             CLI.run(~w(explain --tenant t b a), opts)

    assert Enum.count(Audit.recent_events(opts[:audit_server]), &(&1.action == :explain)) == 4
    assert {:error, :forbidden} = CLI.run(~w(explain --tenant other a b), opts)

    assert {:error, :forbidden} =
             CLI.run(~w(explain --tenant t a b), Keyword.put(opts, :credential, "a"))

    assert {:error, :unauthorized} =
             CLI.run(~w(explain --tenant t a b), Keyword.put(opts, :credential, "invalid"))

    :ok = Audit.set_sink_status(:down, opts[:audit_server])
    assert {:error, :audit_unavailable} = CLI.run(~w(explain --tenant t a b), opts)
  end

  test "dev coordination verifies all four steps and cleans up after itself" do
    output =
      ExUnit.CaptureIO.capture_io(fn ->
        assert {:ok,
                %{
                  discovery: "attested",
                  hidden_sender_alias: "private",
                  ask_reply: "yes",
                  reverse_notify: "denied",
                  inbox: "acknowledged"
                }} = CLI.main(~w(dev coordination))
      end)

    assert Jason.decode!(output)["reverse_notify"] == "denied"
    refute Process.whereis(Mesh.Supervisor.names(Mesh.DevCoordination)[:name])
  end
end
