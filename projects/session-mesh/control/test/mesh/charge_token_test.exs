defmodule Mesh.Meter.ChargeTokenTest do
  use ExUnit.Case, async: true
  alias Mesh.Keys
  alias Mesh.Meter.{Broker, ChargeToken, Outbox}

  setup do
    keys = start_supervised!({Keys, name: nil})
    opts = [keys_server: keys, invalidated_jtis: :ets.new(__MODULE__, [:set, :public])]

    claims = %{
      jti: "j_1",
      tenant_id: "t_1",
      session_id: "s_1",
      actor_uid: "a_1",
      activation_id: "v_1",
      request_id: "r_1",
      trace_id: "tr_1",
      subjects: [%{kind: "tenant", id: "t_1"}, %{kind: "user", id: "u_abc"}],
      limits: [%{unit_kind: "customer_credits", max_units: 120}],
      exp: System.system_time(:second) + 120
    }

    %{opts: opts, claims: claims, keys: keys}
  end

  test "only the dedicated charge key signs the broker claims", %{
    keys: keys,
    opts: opts,
    claims: claims
  } do
    {kid, key} = Keys.current_key(:charge_token, keys)
    {:ok, token} = ChargeToken.mint(claims, opts)

    assert %{fields: %{"typ" => "mesh-charge+jwt", "kid" => ^kid}} =
             JOSE.JWT.peek_protected(token)

    assert {true, %{fields: %{"aud" => "llm-broker"}}, _} =
             JOSE.JWT.verify_strict(key, ["EdDSA"], token)

    assert {:ok, verified} = ChargeToken.verify(token, opts)
    assert verified == Map.merge(claims, %{aud: "llm-broker", workload_asserted: false})
    {:ok, _} = Keys.rotate(:charge_token, keys)
    assert {:ok, ^verified} = ChargeToken.verify(token, opts)
    {:ok, _} = Keys.rotate(:charge_token, keys)
    assert {:error, :invalid_token} = ChargeToken.verify(token, opts)
  end

  test "rejects other audiences, token types, keys and malformed tokens", %{
    keys: keys,
    claims: claims,
    opts: opts
  } do
    {kid, key} = Keys.current_key(:charge_token, keys)
    {_, other} = Keys.current_key(:mesh_jwt, keys)
    header = %{"alg" => "EdDSA", "typ" => "mesh-charge+jwt", "kid" => kid}
    body = Map.put(claims, :aud, "llm-broker")

    for {signer, hdr, payload} <- [
          {key, Map.put(header, "typ", "JWT"), body},
          {key, header, %{body | aud: "elsewhere"}},
          {other, header, body}
        ] do
      {_, token} = JOSE.JWT.sign(signer, hdr, payload) |> JOSE.JWS.compact()
      assert {:error, :invalid_token} = ChargeToken.verify(token, opts)
    end

    for field <- ~w(jti tenant_id actor_uid session_id activation_id request_id trace_id
                    attempt_id usage_event_id holder_id)a do
      payload = Map.put(body, field, "192.0.2.1")
      {_, token} = JOSE.JWT.sign(key, header, payload) |> JOSE.JWS.compact()
      assert {:error, :invalid_claims} = ChargeToken.verify(token, opts)
    end

    assert {:error, :invalid_token} = ChargeToken.verify("broken", opts)
    expired = %{body | exp: System.system_time(:second)}
    {_, token} = JOSE.JWT.sign(key, header, expired) |> JOSE.JWS.compact()
    assert {:error, :expired} = ChargeToken.verify(token, opts)
    assert {:error, :expired} = ChargeToken.mint(expired, opts)
  end

  test "MESH-11 rejects PII before signing and requires a valid unit cap", %{
    opts: opts,
    claims: claims
  } do
    for id <- ["user@example.test", "two words", "127.0.0.1", "a\tb", ""] do
      assert {:error, :invalid_subject} =
               ChargeToken.mint(%{claims | subjects: [%{kind: "user", id: id}]}, opts)
    end

    for limits <- [
          [],
          [%{unit_kind: "req_per_sec", max_units: 1}],
          [%{unit_kind: "execution_budget", max_units: 0}],
          claims.limits ++ claims.limits
        ] do
      assert {:error, :invalid_limits} = ChargeToken.mint(%{claims | limits: limits}, opts)
    end

    for field <- Map.keys(claims) do
      assert {:error, _} = ChargeToken.mint(Map.delete(claims, field), opts)
    end
  end

  test "a shared sandbox assertion ends with its request", %{opts: opts, claims: claims} do
    {:ok, token} = ChargeToken.mint(Map.put(claims, :workload_asserted, true), opts)
    assert {:ok, %{workload_asserted: true}} = ChargeToken.verify(token, opts)
    :ok = ChargeToken.invalidate(claims.jti, opts)
    assert {:error, :invalidated} = ChargeToken.verify(token, opts)
  end

  defmodule Ledger do
    @behaviour Mesh.Meter.Adapter

    @impl true
    def reserve(params, opts) do
      send(opts[:observer], {:reserved, params})

      {:ok,
       %{
         reservation_id: "bucket",
         fencing_epoch: 1,
         granted_units: params.requested_units,
         expires_at_ms: System.system_time(:millisecond) + 30_000
       }}
    end

    @impl true
    def settle(params, opts) do
      send(opts[:observer], {:settled, params})
      {:ok, Map.put(params, :expires_at_ms, System.system_time(:millisecond) + 30_000)}
    end

    @impl true
    def emit_usage(_, _), do: :ok
  end

  @tag :tmp_dir
  test "the broker checks the signed cap and ceiling, then dispatches identical retries once",
       %{opts: opts, claims: claims, tmp_dir: dir} do
    outbox = start_supervised!({Outbox, name: nil, data_dir: dir})

    broker =
      start_supervised!(
        {Broker,
         opts ++
           [
             name: nil,
             holder_id: "pod",
             outbox: outbox,
             adapter: Ledger,
             adapter_opts: [observer: self()]
           ]}
      )

    {:ok, token} = ChargeToken.mint(claims, opts)

    spec = %{
      charge_token: token,
      idempotency_key: "key",
      request_hash: "same",
      estimated_units: 6,
      actual_units_fn: fn %{used: n} -> n end,
      cost_basis: %{model: "model", input_tokens_est: 2, max_output_tokens: 4},
      max_token_ceiling: 6
    }

    deny = fn -> flunk("unexpected dispatch") end

    assert {:error, :insufficient_funds} =
             Broker.execute_call(%{spec | estimated_units: 121}, deny, server: broker)

    assert {:error, :token_ceiling_exceeded} =
             Broker.execute_call(%{spec | max_token_ceiling: 5}, deny, server: broker)

    refute_received {:reserved, _}

    assert {:ok, %{charged_units: 3} = receipt} =
             Broker.execute_call(
               spec,
               fn ->
                 assert_received {:reserved, %{jti_cap: 120}}

                 assert_received {:settled,
                                  %{authorized_through_units: 6, spent_units: 0, final: false}}

                 assert [%{status: :in_flight}] = Outbox.pending_attempts(server: outbox)
                 {:ok, %{used: 3}}
               end,
               server: broker
             )

    assert_received {:settled, %{spent_units: 3, usage_events: [event]}}
    assert event.usage_event_id == receipt.usage_event_id
    assert {:ok, ^receipt} = Broker.execute_call(spec, deny, server: broker)

    assert {:error, :conflict} =
             Broker.execute_call(%{spec | request_hash: "different"}, deny, server: broker)

    assert [%{status: :settled}] = Outbox.all_attempts(server: outbox)
  end
end

defmodule Mesh.Meter.ChargeTokenEnvTest do
  use ExUnit.Case, async: false
  alias Mesh.Keys
  alias Mesh.Meter.ChargeToken

  @tag :tmp_dir
  test "shared charge_token keys load identically across replicas and serve JWKS only when meter is enabled",
       %{tmp_dir: dir} do
    claims = %{
      jti: "j_1",
      tenant_id: "t_1",
      session_id: "s_1",
      actor_uid: "a_1",
      activation_id: "v_1",
      request_id: "r_1",
      trace_id: "tr_1",
      subjects: [%{kind: "tenant", id: "t_1"}],
      limits: [%{unit_kind: "provider_cash_exposure", max_units: 120}],
      exp: System.system_time(:second) + 120
    }

    seed = :crypto.strong_rand_bytes(32)
    path = Path.join(dir, "charge.json")
    File.write!(path, Jason.encode!([%{"kid" => "c1", "key" => Base.encode64(seed)}]))

    k1 = start_supervised!({Keys, name: nil, charge_token_keys: [{"c1", seed}]}, id: :ck1)
    k2 = start_supervised!({Keys, name: nil, charge_token_keys: [{"c1", seed}]}, id: :ck2)
    assert Keys.jwks(:charge_token, k1) == Keys.jwks(:charge_token, k2)
    {:ok, token} = ChargeToken.mint(claims, keys_server: k1)
    assert {:ok, %{jti: "j_1"}} = ChargeToken.verify(token, keys_server: k2)

    prev = System.get_env("MESH_CHARGE_KEYS_FILE")

    on_exit(fn ->
      if prev,
        do: System.put_env("MESH_CHARGE_KEYS_FILE", prev),
        else: System.delete_env("MESH_CHARGE_KEYS_FILE")
    end)

    System.put_env("MESH_CHARGE_KEYS_FILE", path)

    k3 = start_supervised!({Keys, name: nil}, id: :ck3)
    assert Keys.jwks(:charge_token, k3) == Keys.jwks(:charge_token, k1)
    assert {:ok, %{jti: "j_1"}} = ChargeToken.verify(token, keys_server: k3)

    bad_path = Path.join(dir, "bad.json")
    File.write!(bad_path, "not valid")
    System.put_env("MESH_CHARGE_KEYS_FILE", bad_path)
    assert {:error, :invalid_charge_token_key} = GenServer.start(Keys, name: nil)
    System.delete_env("MESH_CHARGE_KEYS_FILE")

    disabled = Mesh.Config.default()
    enabled = put_in(disabled.extensions.meter.enabled, true)

    conn_off =
      Plug.Test.conn(:get, "/.well-known/mesh-charge-jwks.json")
      |> Mesh.Router.call(config: disabled, keys_server: k1)

    assert conn_off.status == 404

    conn_on =
      Plug.Test.conn(:get, "/.well-known/mesh-charge-jwks.json")
      |> Mesh.Router.call(config: enabled, keys_server: k1)

    assert conn_on.status == 200
    assert Plug.Conn.get_resp_header(conn_on, "cache-control") == ["no-store"]
    assert Jason.decode!(conn_on.resp_body) == Keys.jwks(:charge_token, k1)
  end
end
