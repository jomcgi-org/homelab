defmodule Mesh.MeterBrokerTest do
  use ExUnit.Case, async: true
  alias Mesh.Meter.{Broker, ChargeToken, Outbox}

  @moduletag :tmp_dir

  defmodule Ledger do
    @behaviour Mesh.Meter.Adapter

    @impl true
    def reserve(req, opts) do
      send(opts[:observer], {:reserve, req})

      {:ok,
       %{
         reservation_id: req.request_id,
         fencing_epoch: 1,
         granted_units: if(opts[:exact], do: req.min_units, else: req.requested_units),
         expires_at_ms: System.system_time(:millisecond) + 30_000
       }}
    end

    @impl true
    def settle(req, opts) do
      send(opts[:observer], {:settle, req})

      ack = {:ok, Map.put(req, :expires_at_ms, System.system_time(:millisecond) + 30_000)}

      cond do
        opts[:reject_usage] && req.usage_events != [] ->
          {:error, :invalid_settlement}

        opts[:commits] && req.usage_events != [] ->
          # Commit once, lose the first reply and reject a changed replay.
          key = {req.reservation_id, req.settle_seq}

          case :ets.lookup(opts[:commits], key) do
            [] ->
              :ets.insert(opts[:commits], {key, req})
              send(opts[:observer], {:debit, req.spent_units})
              {:error, :timeout}

            [{^key, ^req}] ->
              ack

            _ ->
              {:error, :conflict}
          end

        true ->
          ack
      end
    end

    @impl true
    def emit_usage(_, _), do: :ok
  end

  defmodule Stub do
    def reserve(observer, req, opts) do
      send(observer, {:reserve_auth, req.holder_id, opts[:metadata]})
      {:error, %GRPC.RPCError{status: 6, message: "conflict"}}
    end

    def settle({observer, status, message}, _, opts) do
      send(observer, {:metadata, opts[:metadata]})
      {:error, %GRPC.RPCError{status: status, message: message}}
    end
  end

  setup %{tmp_dir: dir} do
    keys = start_supervised!({Mesh.Keys, name: nil})
    opts = [keys_server: keys, invalidated_jtis: :ets.new(__MODULE__, [:set, :public])]
    outbox_opts = [name: nil, data_dir: dir, compact_threshold: 2]
    outbox = start_supervised!({Outbox, outbox_opts})

    claims = %{
      jti: "test",
      session_id: "session",
      actor_uid: "actor",
      tenant_id: "tenant",
      activation_id: "activation",
      request_id: "request",
      trace_id: "trace",
      exp: System.system_time(:second) + 120,
      subjects: [%{kind: "tenant", id: "tenant"}],
      limits: [%{unit_kind: "customer_credits", max_units: 100}]
    }

    {:ok, token} = ChargeToken.mint(claims, opts)

    spec = %{
      charge_token: token,
      estimated_units: 4,
      idempotency_key: "once",
      request_hash: "hash",
      max_token_ceiling: 6,
      cost_basis: %{model: "model", input_tokens_est: 2, max_output_tokens: 4}
    }

    %{opts: opts, outbox: outbox, outbox_opts: outbox_opts, claims: claims, spec: spec}
  end

  defp broker(ctx, adapter_opts \\ []) do
    start_supervised!(
      {Broker,
       ctx.opts ++
         [
           name: nil,
           holder_id: "pod",
           outbox: ctx.outbox,
           bucket_pct: 25,
           adapter: Ledger,
           adapter_opts: [observer: self()] ++ adapter_opts
         ]}
    )
  end

  test "opaque identifiers are validated before signing", ctx do
    for key <- ~w(jti tenant_id actor_uid session_id activation_id request_id trace_id attempt_id usage_event_id holder_id)a,
        value <- ["192.0.2.1", "a@example.org", "a b", "a\n", String.duplicate("x", 129), ""] do
      assert {:error, :invalid_claims} = ChargeToken.mint(Map.put(ctx.claims, key, value), ctx.opts)
    end
  end

  test "revocation blocks both waiters and cached results", ctx do
    b = broker(ctx)
    parent = self()

    task =
      Task.async(fn ->
        Broker.execute_call(ctx.spec, fn ->
          send(parent, :started)
          receive do
            :finish -> {:ok, :answer, 1}
          end
        end, broker: b)
      end)

    assert_receive :started, 5_000
    :ok = ChargeToken.invalidate(ctx.claims.jti, ctx.opts)
    deny = fn -> flunk("dispatched a revoked token") end
    assert {:error, :invalidated} = Broker.execute_call(ctx.spec, deny, broker: b)
    send(task.pid, :finish)
    assert {:ok, _} = Task.await(task)
    assert {:error, :invalidated} = Broker.execute_call(ctx.spec, deny, broker: b)
  end

  test "lookup checks the cache deadline even before the next sweep", ctx do
    b = broker(ctx)
    assert {:ok, _} = Broker.execute_call(ctx.spec, fn -> {:ok, :answer, 1} end, broker: b)

    :sys.replace_state(b, fn state ->
      [{key, _}] = Map.to_list(state.cache)
      put_in(state.cache[key].exp, System.system_time(:second))
    end)

    assert {:error, :expired} =
             Broker.execute_call(ctx.spec, fn -> flunk("redispatched") end, broker: b)
  end

  test "expired signed credentials cannot retrieve a cached response", ctx do
    b = broker(ctx)
    deadline = System.system_time(:second) + 2
    {:ok, token} = ChargeToken.mint(%{ctx.claims | exp: deadline}, ctx.opts)
    spec = %{ctx.spec | charge_token: token}
    assert {:ok, _} = Broker.execute_call(spec, fn -> {:ok, :answer, 1} end, broker: b)
    Process.sleep(max(0, deadline * 1000 - System.system_time(:millisecond) + 1))
    assert {:error, :expired} = Broker.execute_call(spec, fn -> flunk("redispatched") end, broker: b)
  end

  test "the broker authorizes each attempt before dispatch even with an exact grant", ctx do
    b = broker(ctx, exact: true)
    deny = fn _ -> flunk("dispatched over ceiling") end

    for spec <- [
          Map.delete(ctx.spec, :max_token_ceiling),
          %{ctx.spec | max_token_ceiling: 5},
          %{ctx.spec | max_token_ceiling: 0},
          %{ctx.spec | max_token_ceiling: "6"}
        ] do
      assert {:error, :token_ceiling_exceeded} = Broker.execute_call(spec, deny, broker: b)
    end

    assert {:error, :insufficient_funds} =
             Broker.execute_call(%{ctx.spec | estimated_units: 0}, deny, broker: b)

    legacy =
      ctx.spec
      |> Map.delete(:max_token_ceiling)
      |> put_in([:cost_basis, :max_output_tokens], 8_192)

    assert {:error, :token_ceiling_exceeded} =
             Broker.execute_call(legacy, fn -> flunk("unbounded legacy dispatch") end, broker: b)

    refute_received {:reserve, _}

    for key <- ["one", "two"] do
      provider = fn spec ->
        assert spec.max_token_ceiling == 6
        assert spec.cost_basis.max_output_tokens == 4
        assert_received {:reserve, %{bucket_pct: 25, min_units: 4}}
        assert_received {:settle, %{final: false, unresolved_attempt_ids: [id]} = auth}
        assert auth.unresolved_worst_case_units == %{id => 4}
        assert [%{attempt_id: ^id}] = Outbox.pending_attempts(server: ctx.outbox)
        {:ok, :answer, 1}
      end

      assert {:ok, %{attempt_id: id}} =
               Broker.execute_call(%{ctx.spec | idempotency_key: key}, provider, broker: b)

      assert_received {:settle, %{final: true, spent_units: 1, usage_events: [%{attempt_id: ^id}]}}
    end

    assert Outbox.recovery_state(server: ctx.outbox) == {%{}, []}
    assert [] = Outbox.all_attempts(server: ctx.outbox)
  end

  test "only explicit epoch fences can acknowledge pending attempts", ctx do
    for {status, message, reason} <- [
          {9, "fenced: stale", :fenced},
          {9, "counter regression", :invalid_settlement},
          {3, "fenced: bad sequence", :invalid_settlement}
        ] do
      opts = [stub: Stub, channel: {self(), status, message}, auth_token: "service", charge_token: "grant"]
      assert {:error, ^reason} = Mesh.Meter.GRPC.settle(%{}, opts)
      assert_received {:metadata, %{"authorization" => "Bearer service", "x-mesh-charge-token" => "grant"}}
    end

    b = broker(ctx, reject_usage: true)
    assert {:ok, _} = Broker.execute_call(ctx.spec, fn -> {:ok, :answer, 1} end, broker: b)
    assert {:ok, %{recovered: 0}} = Broker.recover_outbox(b)
    assert [%{status: :finished, actual_units: 1}] = Outbox.pending_attempts(server: ctx.outbox)
  end

  test "idle recovery replays a committed non-final before closing at the next sequence", ctx do
    b = broker(ctx, commits: :ets.new(:commits, [:set, :public]))
    assert {:ok, receipt} = Broker.execute_call(ctx.spec, fn -> {:ok, :answer, 2} end, broker: b)
    assert_received {:settle, %{settle_seq: 1, usage_events: []}}
    assert_received {:settle, %{settle_seq: 2, final: false, usage_events: [event]} = original}
    assert event.usage_event_id == receipt.usage_event_id
    assert_received {:debit, 2}
    assert [%{status: :finished}] = Outbox.pending_attempts(server: ctx.outbox)

    assert {:ok, %{recovered: 1, late_debits: 0}} = Broker.recover_outbox(b)
    assert_received {:settle, ^original}
    assert_received {:settle, %{settle_seq: 3, final: true, spent_units: 2, usage_events: []}}
    assert Outbox.recovery_state(server: ctx.outbox) == {%{}, []}
    assert {:ok, %{recovered: 0}} = Broker.recover_outbox(b)
    refute_received {:settle, _}
    refute_received {:debit, _}
  end

  test "idle recovery preserves a lost final acknowledgement on an exact grant", ctx do
    b = broker(ctx, exact: true, commits: :ets.new(:commits, [:set, :public]))
    assert {:ok, _} = Broker.execute_call(ctx.spec, fn -> {:ok, :answer, 1} end, broker: b)
    assert_received {:settle, %{settle_seq: 1, usage_events: []}}
    assert_received {:settle, %{settle_seq: 2, final: true} = original}
    assert_received {:debit, 1}
    assert {:ok, %{recovered: 1}} = Broker.recover_outbox(b)
    assert_received {:settle, ^original}
    assert Outbox.recovery_state(server: ctx.outbox) == {%{}, []}
    refute_received {:settle, _}
    refute_received {:debit, _}
  end

  test "sweeps finalize idle partial buckets and retire checkpoints across compaction", ctx do
    b = broker(ctx)
    opts = [server: ctx.outbox]

    for n <- 1..12 do
      spec = %{ctx.spec | idempotency_key: "partial-#{n}"}
      assert {:ok, _} = Broker.execute_call(spec, fn -> {:ok, :answer, 1} end, broker: b)
      assert {checkpoints, []} = Outbox.recovery_state(opts)
      assert map_size(checkpoints) == 1
      assert {:ok, _} = Broker.recover_outbox(b)
      assert_received {:settle, %{final: true, spent_units: 1, usage_events: []}}
      assert Outbox.recovery_state(opts) == {%{}, []}
    end

    :ok = stop_supervised(Broker)
    :ok = stop_supervised(Outbox)
    outbox = start_supervised!({Outbox, ctx.outbox_opts})
    assert Outbox.recovery_state(server: outbox) == {%{}, []}
  end

  test "recovery closes a checkpoint without a live bucket or pending events", ctx do
    opts = [server: ctx.outbox]
    attempt = %{
      reservation_id: "orphan",
      fencing_epoch: 1,
      attempt_id: "done",
      subjects: ctx.claims.subjects
    }

    :ok = Outbox.record_attempt(attempt, opts)
    event = %{attempt_id: "done", usage_event_id: "event"}
    :ok = Outbox.complete_attempt("done", 2, event, opts)

    :ok = Outbox.acknowledge(%{
      reservation_id: "orphan",
      fencing_epoch: 1,
      settle_seq: 4,
      authorized_through_units: 8,
      usage_events: [event],
      unresolved_attempt_ids: [],
      final: false
    }, opts)

    b = broker(ctx)
    assert {:ok, _} = Broker.recover_outbox(b)
    assert_received {:settle, %{reservation_id: "orphan", final: true, settle_seq: 5,
                                spent_units: 2, authorized_through_units: 8, usage_events: []}}
    assert Outbox.recovery_state(opts) == {%{}, []}
    assert {:ok, _} = Broker.recover_outbox(b)
    refute_received {:settle, _}
  end

  test "compaction preserves pending events, open holds and cumulative counters on replay", ctx do
    opts = [server: ctx.outbox]
    path = Path.join(ctx.tmp_dir, "attempts.log")

    for n <- 1..4 do
      id = "a-#{n}"
      attempt = %{
        attempt_id: id,
        reservation_id: "r",
        fencing_epoch: 1,
        settle_seq: n,
        authorized_through_units: 20,
        worst_case_units: 5,
        subjects: ctx.claims.subjects
      }

      :ok = Outbox.record_attempt(attempt, opts)

      if n != 4 do
        event = %{attempt_id: id, usage_event_id: "e-#{n}"}
        :ok = Outbox.complete_attempt(id, n, event, opts)
      end
    end

    before = File.stat!(path).size
    :ok = Outbox.mark_settled(["a-1", "a-2"], opts)
    assert File.stat!(path).size < before
    refute File.exists?(path <> ".new")
    :ok = stop_supervised(Outbox)
    File.write!(path, <<0, 1>>, [:append])
    outbox = start_supervised!({Outbox, ctx.outbox_opts})
    assert {checkpoints, pending} = Outbox.recovery_state(server: outbox)
    assert checkpoints[{"r", 1}] == %{settled_units: 3, settled_seq: 2}
    assert length(pending) == 2

    b = broker(%{ctx | outbox: outbox})
    assert {:ok, %{recovered: 1}} = Broker.recover_outbox(b)

    assert_received {:settle, %{spent_units: 6, settle_seq: seq, final: true,
                                unresolved_attempt_ids: ["a-4"], usage_events: [%{attempt_id: "a-3"}]}}
    assert seq > 4
    assert [%{attempt_id: "a-4"}] = Outbox.pending_attempts(server: outbox)
    event = %{attempt_id: "a-4", usage_event_id: "e-4"}
    :ok = Outbox.complete_attempt("a-4", 4, event, server: outbox)
    assert {:ok, %{recovered: 1}} = Broker.recover_outbox(b)
    assert_received {:settle, %{spent_units: 10, settle_seq: next, unresolved_attempt_ids: []}}
    assert next > seq
    assert Outbox.recovery_state(server: outbox) == {%{}, []}
  end

  test "each broker reads only its own isolated token file on the shared meter endpoint", ctx do
    for i <- 0..2 do
      holder = "session-mesh-#{i}"
      pod_dir = Path.join(ctx.tmp_dir, holder)
      File.mkdir!(pod_dir)
      token_file = Path.join(pod_dir, "token")
      File.write!(token_file, "credential-#{i}\n")
      expected = "Bearer credential-#{i}"

      b =
        start_supervised!(
          {Broker,
           ctx.opts ++
             [
               name: nil,
               holder_id: holder,
               auth_token_file: token_file,
               outbox: ctx.outbox,
               channel: self(),
               adapter_opts: [stub: Stub]
             ]}
        )

      assert {:error, :conflict} =
               Broker.execute_call(ctx.spec, fn -> flunk("unexpected dispatch") end, broker: b)

      assert_received {:reserve_auth, ^holder, %{"authorization" => ^expected}}
      :ok = stop_supervised(Broker)
    end
  end

  test "projected pod token files rotate and fail closed when missing or invalid", ctx do
    token_file = Path.join(ctx.tmp_dir, "token")

    opts = [
      stub: Stub,
      channel: {self(), 6, "conflict"},
      auth_token_file: token_file,
      holder_id: "pod"
    ]

    for token <- ["first", "second"] do
      File.write!(token_file, token)
      assert {:error, :conflict} = Mesh.Meter.GRPC.settle(%{}, opts)
      assert_received {:metadata, %{"authorization" => "Bearer " <> ^token}}
    end

    remote = [endpoint: "meter.example:443", tls_ca_file: nil] ++ opts
    assert {:error, :tls_required} = Mesh.Meter.GRPC.settle(%{}, remote)
    File.write!(token_file, "  \n")
    assert {:error, :unavailable} = Mesh.Meter.GRPC.settle(%{}, opts)

    assert {:error, :unavailable} =
             Mesh.Meter.GRPC.settle(%{}, Keyword.put(opts, :auth_token_file, Path.join(ctx.tmp_dir, "missing")))

    refute_received {:metadata, _}
    assert {:error, :conflict} = Mesh.Meter.GRPC.settle(%{}, [auth_token: "explicit"] ++ opts)
    assert_received {:metadata, %{"authorization" => "Bearer explicit"}}
  end

  test "remote cleartext connections reject service and charge credentials before dispatch" do
    plain = [endpoint: "meter.example:443", tls_ca_file: nil, auth_token: ""]

    for credential <- [[auth_token: "service"], [charge_token: "grant"]] do
      opts = Keyword.merge(plain, credential)
      assert {:error, :tls_required} = Mesh.Meter.GRPC.connect(opts)
      assert {:error, :tls_required} = Mesh.Meter.GRPC.settle(%{}, opts)
    end

    channel = {self(), 9, "blocked"}
    opts = [stub: Stub, channel: channel] ++ plain
    assert {:error, :tls_required} = Mesh.Meter.GRPC.settle(%{charge_token: "grant"}, opts)
    refute_received {:metadata, _}

    reused = [channel: %GRPC.Channel{host: "remote", scheme: "http"}, tls_ca_file: "ca.pem"]
    assert {:error, :tls_required} = Mesh.Meter.GRPC.settle(%{charge_token: "grant"}, reused)

    dev = Keyword.put(opts, :allow_insecure_local, true)
    assert {:error, :invalid_settlement} = Mesh.Meter.GRPC.settle(%{charge_token: "grant"}, dev)
    assert_received {:metadata, %{"x-mesh-charge-token" => "grant"}}

    for endpoint <- ["localhost:50052", "127.0.0.1:50052", "[::1]:50052"] do
      local = Keyword.put(opts, :endpoint, endpoint)
      assert {:error, :invalid_settlement} = Mesh.Meter.GRPC.settle(%{charge_token: "grant"}, local)
      assert_received {:metadata, %{"x-mesh-charge-token" => "grant"}}
    end
  end

  test "meter TLS verifies the peer and rejects partial client credentials" do
    local = [tls_ca_file: nil, tls_cert_file: nil, tls_key_file: nil]
    assert {:ok, []} = Mesh.Meter.GRPC.tls_options(local)
    ca = Keyword.put(local, :tls_ca_file, "ca.pem")
    assert {:ok, [cred: cred]} = Mesh.Meter.GRPC.tls_options(ca)
    assert cred.ssl == [verify: :verify_peer, cacertfile: "ca.pem"]
    incomplete = Keyword.put(ca, :tls_cert_file, "client.pem")
    assert {:error, :invalid_tls_options} = Mesh.Meter.GRPC.tls_options(incomplete)
    opts = Keyword.put(incomplete, :tls_key_file, "client.key")
    assert {:ok, [cred: cred]} = Mesh.Meter.GRPC.tls_options(opts)
    assert cred.ssl[:verify] == :verify_peer
    assert cred.ssl[:certfile] == "client.pem"
    assert cred.ssl[:keyfile] == "client.key"
  end
end
