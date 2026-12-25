defmodule Mesh.Meter.MintTest do
  use ExUnit.Case, async: true
  import Mesh.TestSupport
  alias Mesh.Adapter.Stub
  alias Mesh.{Audit, Metrics, Router}
  alias Mesh.Meter.ChargeToken

  @path "/.mesh/meter/charge-token"

  defmodule Down do
    def verify_caller(_, _), do: {:error, :unavailable}
  end

  setup context do
    # Each test owns a tree, so its counters start at zero.
    %{opts: opts} = mesh(Module.concat(__MODULE__, "T#{context.line}"))
    Stub.put_token(opts[:stub], "broker.jwt.sig", principal("broker", "broker"))
    %{opts: configure(opts, true, ["broker"])}
  end

  defp configure(opts, enabled, zones) do
    update_in(
      opts[:config].extensions.meter,
      &Map.merge(&1, %{enabled: enabled, charge_token_mint_zones: zones})
    )
  end

  defp body(changes \\ %{}) do
    Map.merge(
      %{
        subjects: [
          %{kind: "tenant", id: "t"},
          %{kind: "atespace", id: "space"},
          %{kind: "actor", id: "turn-1"}
        ],
        limits: [%{unit_kind: "provider_cash_exposure", max_units: 50_000}],
        actor_uid: "uid-1",
        activation_id: "uid-1",
        session_id: "turn-1",
        request_id: "call-1",
        trace_id: "trace-1"
      },
      changes
    )
  end

  @bearer [{"authorization", "Bearer broker.jwt.sig"}]

  defp mint(opts, body \\ body(), headers \\ @bearer) do
    body = if is_binary(body), do: body, else: Jason.encode!(body)
    conn = %{Plug.Test.conn(:post, @path, body) | req_headers: headers} |> Router.call(opts)
    {conn.status, if(conn.resp_body == "", do: nil, else: Jason.decode!(conn.resp_body)), conn}
  end

  # The tree records its first policy load too.
  defp minted(opts) do
    for %{action: :charge_token} = event <- Audit.recent_events(opts[:audit_server]), do: event
  end

  test "a listed service zone gets a signed token for its own tenant", %{opts: opts} do
    now = System.system_time(:second)
    assert {200, issued, conn} = mint(opts)
    assert Plug.Conn.get_resp_header(conn, "cache-control") == ["no-store"]
    assert %{"charge_token" => token, "jti" => jti, "expires_at" => expires} = issued
    assert map_size(issued) == 3
    assert expires in (now + 59)..(now + 62)

    assert {:ok, claims} = ChargeToken.verify(token, keys_server: opts[:keys_server])

    assert claims == %{
             aud: "llm-broker",
             exp: expires,
             jti: jti,
             tenant_id: "t",
             workload_asserted: false,
             subjects: body().subjects,
             limits: body().limits,
             actor_uid: "uid-1",
             activation_id: "uid-1",
             session_id: "turn-1",
             request_id: "call-1",
             trace_id: "trace-1"
           }

    assert {200, %{"jti" => second}, _} = mint(opts)
    assert second != jti

    assert [event, _] = minted(opts)

    assert %{action: :charge_token, tenant_id: "t", actor_id: "broker", request_id: "call-1"} =
             event

    metrics = Metrics.render(metrics_table: opts[:metrics_table])
    assert metrics =~ ~s(session_mesh_meter_charge_tokens_total{result="ok"} 2\n)
    assert metrics =~ ~s(session_mesh_audit_events_total{action="charge_token",result="ok"} 2\n)
    refute metrics =~ token
  end

  test "one credential in either header identifies the caller", %{opts: opts} do
    jwt = "broker.jwt.sig"

    for headers <- [
          [{"x-mesh-authorization", jwt}],
          [{"x-mesh-authorization", "Bearer " <> jwt}]
        ],
        do: assert({200, _, _} = mint(opts, body(), headers))

    for headers <- [
          [],
          [{"authorization", jwt}],
          [{"authorization", "Basic " <> jwt}],
          [{"authorization", "Bearer "}],
          [{"authorization", "Bearer unknown"}],
          [{"authorization", "Bearer #{jwt}, Bearer #{jwt}"}],
          @bearer ++ @bearer,
          @bearer ++ [{"x-mesh-authorization", jwt}],
          [{"x-mesh-authorization", ""}]
        ] do
      assert {401, %{"error" => "unauthorized"}, _} = mint(opts, body(), headers)
    end
  end

  test "the endpoint is off without the meter and refuses each zone by default", %{opts: opts} do
    assert {404, nil, _} = mint(configure(opts, false, ["broker"]))

    for zones <- [[], ["other"]],
        do: assert({403, %{"error" => "forbidden"}, _} = mint(configure(opts, true, zones)))

    # A workload identity of the same tenant stays out.
    assert {403, _, _} = mint(opts, body(), [{"authorization", "Bearer a"}])
    # The zone check comes before the body.
    assert {403, _, _} = mint(opts, "{", [{"authorization", "Bearer a"}])

    for method <- [:get, :put] do
      conn = %{Plug.Test.conn(method, @path) | req_headers: @bearer}
      assert Router.call(conn, opts).status == 404
    end

    assert minted(opts) == []
  end

  test "the caller cannot choose the tenant, the token ID or an assertion", %{opts: opts} do
    for extra <- [
          %{tenant_id: "other"},
          %{tenant_id: "t"},
          %{jti: "chosen"},
          %{exp: 4_000_000_000},
          %{workload_asserted: true},
          %{holder_id: "pod"}
        ],
        do: assert({400, %{"error" => "unknown_field"}, _} = mint(opts, body(extra)))

    subjects = [%{kind: "atespace", id: "space"}, %{kind: "tenant", id: "other"}]
    assert {400, %{"error" => "invalid_subject"}, _} = mint(opts, body(%{subjects: subjects}))
  end

  test "the token lifetime stays inside its bounds", %{opts: opts} do
    for ttl <- [5, 3_600] do
      now = System.system_time(:second)
      assert {200, %{"expires_at" => expires}, _} = mint(opts, body(%{ttl_seconds: ttl}))
      assert expires in (now + ttl)..(now + ttl + 2)
    end

    for ttl <- [0, 4, 3_601, -5, 60.0, "60", nil],
        do: assert({400, %{"error" => "invalid_ttl"}, _} = mint(opts, body(%{ttl_seconds: ttl})))
  end

  test "malformed requests never reach the signer", %{opts: opts} do
    for bad <- ["", "{", "[]", "null", "1"],
        do: assert({400, _, _} = mint(opts, bad))

    for field <- Map.keys(body()),
        do: assert({400, _, _} = mint(opts, Map.delete(body(), field)))

    for bad <- [
          %{subjects: []},
          %{subjects: "tenant"},
          %{subjects: [%{kind: "user", id: "a@example.test"}]},
          %{subjects: ["tenant"]},
          %{limits: []},
          %{limits: [%{unit_kind: "req_per_sec", max_units: 1}]},
          %{limits: [%{unit_kind: "provider_cash_exposure", max_units: 0}]},
          %{actor_uid: "192.0.2.1"},
          %{session_id: "two words"},
          %{trace_id: 7}
        ],
        do: assert({400, _, _} = mint(opts, body(bad)))

    assert {413, _, _} = mint(opts, body(%{trace_id: String.duplicate("a", 70_000)}))
    metrics = Metrics.render(metrics_table: opts[:metrics_table])
    refute metrics =~ ~s(session_mesh_meter_charge_tokens_total{result="ok"})
    assert minted(opts) == []
  end

  test "a runtime or key outage is unavailable, not a refusal", %{opts: opts} do
    assert {503, %{"error" => "unavailable"}, _} = mint(Keyword.put(opts, :runtime, {Down, []}))

    assert {503, %{"error" => "keys_unavailable"}, _} =
             mint(Keyword.put(opts, :keys_server, :missing_keys_server))

    assert Metrics.render(metrics_table: opts[:metrics_table]) =~
             ~s(session_mesh_meter_charge_tokens_total{result="unavailable"} 2\n)
  end
end
