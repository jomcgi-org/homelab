defmodule Mesh.MetricsTest do
  use ExUnit.Case, async: true
  import Mesh.TestSupport
  alias Mesh.{Metrics, RouteSync, Router}
  alias Mesh.Meter.{Broker, ChargeToken, GRPC, Outbox}

  @table __MODULE__.Counters
  @opts [table: @table]
  @gauges ~w(session_mesh_sessions_active session_mesh_policy_version
             session_mesh_stream_proxy_active_streams session_mesh_idp_propagation_lag_ms
             session_mesh_wake_circuit_open session_mesh_meter_overage_pending)
  @counters ~w(session_mesh_empty_wake_trips_total session_mesh_suspend_failures_total
               session_mesh_mcp_requests_total session_mesh_policy_reloads_total
               session_mesh_audit_events_total session_mesh_ingress_requests_total
               session_mesh_stream_proxy_revocations_total session_mesh_wake_calls_total
               session_mesh_meter_reserve_total session_mesh_meter_settle_total
               session_mesh_meter_units_spent_total session_mesh_rate_lease_decisions_total
               session_mesh_meter_charge_tokens_total session_mesh_meter_admissions_total
               session_mesh_meter_settlements_total session_mesh_meter_overage_units_total)
  @cut :session_mesh_revocation_cut_ms

  setup do
    start_supervised!({Metrics, name: nil, table: @table})
    :ok
  end

  test "every outage counter exposes zero before the first failure" do
    for {metric, key, values} <- [
          {:session_mesh_audit_events_total, :action, ~w(policy_reload explain admin)},
          {:session_mesh_meter_reserve_total, :unit_kind,
           ~w(customer_credits execution_budget provider_cash_exposure)}
        ],
        value <- values do
      series = ~s(#{metric}{#{key}="#{value}",result="unavailable"})
      assert Metrics.render(@opts) =~ "#{series} 0\n"
      Metrics.inc(metric, %{key => value, result: :unavailable}, 1, @opts)
      assert Metrics.render(@opts) =~ "#{series} 1\n"
    end
  end

  test "GET /metrics declares all metric families and reads live gauges" do
    %{opts: opts} = mesh(__MODULE__.Tree)
    start_supervised!({RouteSync, name: opts[:route_sync], route_table: opts[:route_table]})
    assert :ok = RouteSync.record_idp_lag(321, opts)
    assert request(opts, "a", "attach") == 200
    assert request(opts, "a", "person@example.org") == 404

    conn = Router.call(Plug.Test.conn(:get, "/metrics"), opts)
    assert conn.status == 200

    assert Plug.Conn.get_resp_header(conn, "content-type") ==
             ["text/plain; version=0.0.4; charset=utf-8"]

    body = conn.resp_body
    assert length(Regex.scan(~r/^# TYPE /m, body)) == 23

    for name <- @gauges ++ @counters ++ [to_string(@cut)] do
      type =
        cond do
          name in @gauges -> "gauge"
          name in @counters -> "counter"
          true -> "histogram"
        end

      assert body =~ "# HELP #{name} "
      assert body =~ "# TYPE #{name} #{type}\n"
    end

    assert body =~ "session_mesh_sessions_active 1\n"
    assert body =~ "session_mesh_policy_version 1\n"
    assert body =~ "session_mesh_idp_propagation_lag_ms 321\n"
    assert body =~ "session_mesh_stream_proxy_active_streams 0\n"
    assert body =~ ~s(session_mesh_mcp_requests_total{tool="attach",status="200"} 1\n)
    assert body =~ ~s(session_mesh_mcp_requests_total{tool="other",status="404"} 1\n)
    refute body =~ "person@example.org"
    assert String.ends_with?(body, "\n")
  end

  test "authentication failures and proxy-only requests keep their status and path" do
    config = put_in(Mesh.Config.default().wedges.ingress.enabled, true)
    opts = [config: config, metrics_table: @table, wake_gate: __MODULE__.Gate]
    start_supervised!({Mesh.Ingress.WakeGate, Keyword.put(opts, :name, opts[:wake_gate])})
    assert Router.call(Plug.Test.conn(:post, "/mcp"), opts).status == 401
    assert Router.call(Plug.Test.conn(:get, "/.mesh/ext_authz/path"), opts).status == 401

    proxy = Router.call(Plug.Test.conn(:get, "/metrics"), [proxy_only: true] ++ opts)
    assert proxy.status == 403
    assert proxy.resp_body == "forbidden"

    body = Metrics.render(@opts)
    assert body =~ ~s(session_mesh_mcp_requests_total{tool="unknown",status="401"} 1\n)
    assert body =~ ~s(session_mesh_ingress_requests_total{mode="ext_authz",status="401"} 1\n)
    assert body =~ ~s(session_mesh_ingress_requests_total{mode="proxy",status="403"} 1\n)
  end

  test "updates are safe while the owner is down and gauges default to zero" do
    stop_supervised!(Metrics)
    assert :ok = Metrics.inc(:session_mesh_policy_reloads_total, %{result: :ok}, 1, @opts)
    assert :ok = Metrics.set_gauge(:session_mesh_wake_circuit_open, 1, %{}, @opts)
    assert :ok = Metrics.observe_histogram(@cut, 5, @opts)
    body = Metrics.render(@opts)
    for name <- @gauges, do: assert(body =~ "#{name} 0\n")
    assert body =~ "#{@cut}_count 0\n"
  end

  test "the cumulative histogram includes boundaries and the overflow bucket" do
    for ms <- [10, 50, 501, 30_001], do: Metrics.observe_histogram(@cut, ms, @opts)
    body = Metrics.render(@opts)

    for {le, count} <- [
          {10, 1},
          {50, 2},
          {100, 2},
          {500, 2},
          {1000, 3},
          {5000, 3},
          {15_000, 3},
          {30_000, 3},
          {"+Inf", 4}
        ] do
      assert body =~ ~s(#{@cut}_bucket{le="#{le}"} #{count}\n)
    end

    assert body =~ "#{@cut}_sum 30562\n#{@cut}_count 4\n"
  end

  test "telemetry updates only the selected table and limits labels to a fixed vocabulary" do
    meta = %{metrics_table: @table, action: :notify, actor_id: "private", result: :ok}
    :telemetry.execute([:mesh, :audit, :event], %{}, meta)
    :telemetry.execute([:mesh, :wake, :call], %{circuit_open: 1}, meta)
    :telemetry.execute([:mesh, :policy, :reload], %{}, %{meta | metrics_table: :other})
    :telemetry.execute([:mesh, :rate_lease, :decision], %{}, meta)

    :telemetry.execute(
      [:mesh, :stream_proxy, :revocation],
      %{count: 3, cut_ms: 4.5},
      %{metrics_table: @table, reason: :route, route_id: "private"}
    )

    # The Envoy module sends totals, and the time of a cut after its count.
    :telemetry.execute([:mesh, :stream_proxy, :revocation], %{count: 0, cut_ms: 0}, %{metrics_table: @table})
    Metrics.request(:ingress, :fast_path, "429", [metrics_table: @table], 6)
    Metrics.request(:ingress, :fast_path, 429, metrics_table: @table)

    labels = %{action: "private", result: :ok}
    Metrics.inc(:session_mesh_audit_events_total, labels, 2, @opts)
    Metrics.inc(:session_mesh_audit_events_total, labels, 1, @opts)
    body = Metrics.render(@opts)
    assert body == Metrics.render(@opts)
    refute body =~ "private"
    refute body =~ "session_mesh_policy_reloads_total{"
    assert body =~ ~s(session_mesh_audit_events_total{action="notify",result="ok"} 1\n)
    assert body =~ ~s(session_mesh_audit_events_total{action="other",result="ok"} 3\n)
    assert body =~ ~s(session_mesh_stream_proxy_revocations_total{reason="route"} 3\n)
    refute body =~ ~s(session_mesh_stream_proxy_revocations_total{reason="other"})
    assert body =~ ~s(session_mesh_ingress_requests_total{mode="fast_path",status="429"} 7\n)
    assert body =~ "#{@cut}_sum 4.5\n"
    assert body =~ "session_mesh_wake_circuit_open 1\n"
    assert body =~ ~s(session_mesh_rate_lease_decisions_total{result="ok"} 1\n)
  end

  test "MESH-11 only exports numeric usage attributes for the selected OTLP event" do
    attrs = %{
      "input_tokens" => 8,
      "email" => "private@example.org",
      actor_id: "private",
      route_id: "private",
      charge_token: "private",
      output_tokens: %{name: "private"},
      model: "private",
      cpu_ms: 9,
      turns: 2
    }

    for {kind, key, value} <- [
          {:tokens, "input_tokens", "8"},
          {:turn, "turns", "2"},
          {:infra, "cpu_ms", "9"}
        ] do
      json = Jason.encode!(Metrics.otel_envelope(kind, attrs))
      refute json =~ "private"
      event = Jason.decode!(json)
      assert event["eventName"] == "mesh.#{kind}"
      assert String.to_integer(event["timeUnixNano"]) > 0
      assert event["attributes"] == [%{"key" => key, "value" => %{"intValue" => value}}]
    end
  end

  defmodule Stub do
    def reserve(_observer, %{request_hash: "outage"}, _opts), do: {:error, :unavailable}

    def reserve(observer, request, opts) do
      send(observer, {:reserve, request, opts})

      {:ok,
       %{
         reservation_id: "grant",
         fencing_epoch: 1,
         granted_units: request.requested_units,
         expires_at_ms: System.system_time(:millisecond) + 30_000
       }}
    end

    def settle(observer, request, opts) do
      send(observer, {:settle, request, opts})
      {:ok, Map.put(request, :expires_at_ms, System.system_time(:millisecond) + 30_000)}
    end
  end

  test "unary metadata prefers nonempty request tokens and never leaks into another RPC" do
    opts = [stub: Stub, channel: self(), timeout: 123, charge_token: "fallback"]
    params = %{subjects: [], cost_basis: %{}, charge_token: "specific"}
    assert {:ok, _} = GRPC.reserve(params, opts)
    assert_received {:reserve, request, call}
    refute Map.has_key?(request, :charge_token)
    assert call[:timeout] == 123
    assert call[:metadata] == %{"x-mesh-charge-token" => "specific"}

    assert {:ok, _} = GRPC.settle(%{charge_token: "", usage_events: []}, opts)
    assert_received {:settle, _, fallback}
    assert fallback[:metadata] == %{"x-mesh-charge-token" => "fallback"}

    for token <- [nil, "", 42] do
      assert {:ok, _} = GRPC.settle(%{}, Keyword.put(opts, :charge_token, token))
      assert_received {:settle, _, anonymous}
      refute Keyword.has_key?(anonymous, :metadata)
    end
  end

  @tag :tmp_dir
  test "the broker forwards the verified token on reserve, authorization and final settlement",
       %{tmp_dir: dir} do
    keys = start_supervised!({Mesh.Keys, name: nil})
    outbox = start_supervised!({Outbox, name: nil, data_dir: dir})

    broker =
      start_supervised!(
        {Broker,
         name: nil,
         keys_server: keys,
         holder_id: "holder",
         outbox: outbox,
         metrics_table: @table,
         adapter_opts: [stub: Stub, channel: self()]}
      )

    claims = %{
      jti: "charge",
      tenant_id: "tenant",
      session_id: "session",
      actor_uid: "actor",
      activation_id: "activation",
      request_id: "request",
      trace_id: "trace",
      subjects: [%{kind: "tenant", id: "tenant"}],
      limits: [%{unit_kind: "customer_credits", max_units: 10}],
      exp: System.system_time(:second) + 120
    }

    assert {:ok, token} = ChargeToken.mint(claims, keys_server: keys)

    spec = %{
      charge_token: token,
      estimated_units: 6,
      idempotency_key: "retry",
      request_hash: "same",
      cost_basis: %{model: "model", input_tokens_est: 2, max_output_tokens: 4}
    }

    run = fn -> {:ok, :done, 3} end
    assert {:ok, receipt} = Broker.execute_call(spec, run, broker: broker)
    assert {:ok, ^receipt} = Broker.execute_call(spec, run, broker: broker)
    assert :ok = Broker.flush_all(broker)
    assert_received {:reserve, %{jti: "charge"}, reserve}
    assert_received {:settle, %{spent_units: 0, final: false}, auth}
    assert_received {:settle, %{spent_units: 3, final: false}, usage}
    assert_received {:settle, %{spent_units: 3, final: true}, final}

    for opts <- [reserve, auth, usage, final] do
      assert opts[:metadata] == %{"x-mesh-charge-token" => token}
    end

    retry = %{spec | idempotency_key: nil, request_hash: "outage"}
    assert {:error, :ledger_unavailable} = Broker.execute_call(retry, run, broker: broker)

    refute File.read!(Path.join(dir, "attempts.log")) =~ token
    body = Metrics.render(@opts)
    refute body =~ token

    for result <- ~w(ok unavailable) do
      assert body =~
               ~s(session_mesh_meter_reserve_total{unit_kind="customer_credits",result="#{result}"} 1\n)
    end

    assert body =~ ~s(session_mesh_meter_settle_total{result="ok"} 3\n)
    assert body =~ ~s(session_mesh_meter_units_spent_total{unit_kind="customer_credits"} 3\n)
  end
end
