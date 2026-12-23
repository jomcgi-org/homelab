defmodule Mesh.MeterBudgetRaceTest do
  use ExUnit.Case, async: false
  alias GRPC.Stub
  alias Mesh.Meter.{Broker, ChargeToken, GRPC, Outbox}

  # The ledger snapshot exposes held units but not the IDs sent on final settlement.
  defmodule ObservedLedger do
    @behaviour Mesh.Meter.Adapter
    defdelegate reserve(request, opts), to: GRPC
    defdelegate emit_usage(events, opts), to: GRPC

    def settle(request, opts) do
      if request.final, do: send(opts[:observer], {:final, request})
      GRPC.settle(request, opts)
    end
  end

  @bin System.get_env("METER_ADAPTER_BIN") || System.find_executable("meter-adapter")
  if !@bin, do: @moduletag(skip: "requires METER_ADAPTER_BIN")
  @moduletag :tmp_dir

  @credits "customer_credits"
  @tenant [%{kind: "tenant", id: "t1"}]
  @account "tenant:t1|customer_credits"
  @basis %{
    model: "mock",
    input_tokens_est: 1,
    max_output_tokens: 1,
    service_tier: "standard",
    price_version: "v1",
    credential_source: "provider"
  }

  setup %{tmp_dir: dir} do
    path = Path.join(dir, "fixture.json")
    File.write!(path, Jason.encode!(%{bucket_pct: 10, accounts: []}))

    port =
      Port.open({:spawn_executable, @bin}, [
        :binary,
        :exit_status,
        {:line, 1024},
        args: [
          "--listen", "127.0.0.1:0",
          "--admin-listen", "127.0.0.1:0",
          "--auth-token", "test-meter",
          "--fixture", path
        ]
      ])

    {:os_pid, pid} = Port.info(port, :os_pid)
    on_exit(fn -> System.cmd("kill", ["-TERM", to_string(pid)], stderr_to_stdout: true) end)
    assert_receive {^port, {:data, {:eol, "READY " <> endpoint}}}, 5_000
    assert_receive {^port, {:data, {:eol, "ADMIN " <> admin}}}, 5_000
    start_supervised!({Finch, name: __MODULE__.Client})
    keys = start_supervised!({Mesh.Keys, name: nil})
    %{rpc: [endpoint: endpoint, auth_token: "test-meter"], admin: "http://#{admin}/admin/", keys: keys}
  end

  test "100 concurrent calls share one signed jti across three holders", ctx do
    fund(ctx, @tenant, 1_000)
    other = [%{kind: "tenant", id: "other"}]
    fund(ctx, other, 1_000)
    pods = for i <- 1..3, do: pod(ctx, i)
    cap = 8
    claims = claims("race", cap)
    {:ok, token} = ChargeToken.mint(claims, keys_server: ctx.keys)
    # An unsigned payer override must never replace the signed subject path.
    call = %{
      charge_token: token,
      subjects: other,
      estimated_units: 1,
      cost_basis: @basis,
      request_hash: "same"
    }

    parent = self()

    tasks =
      for i <- 1..100 do
        pod = Enum.at(pods, rem(i, 3))

        Task.async(fn ->
          send(parent, :ready)

          receive do
            :go -> {pod.holder, execute(pod, call)}
          end
        end)
      end

    for _ <- tasks, do: assert_receive(:ready, 5_000)
    for task <- tasks, do: send(task.pid, :go)
    results = Task.await_many(tasks, 30_000)
    successes = for {holder, {:ok, receipt}} <- results, do: {holder, receipt}
    assert [winner] = successes |> Enum.map(&elem(&1, 0)) |> Enum.uniq()
    assert length(successes) == cap

    for {holder, result} <- results do
      if holder != winner do
        assert result == {:error, :conflict}
      else
        assert match?({:ok, %{charged_units: 1}}, result) or
                 result == {:error, :insufficient_funds}
      end
    end

    for pod <- pods, do: assert(:ok = Broker.flush_all(pod.broker))
    ledger = reconcile(ctx)
    assert ledger["jti_spent"] == %{"race" => cap}

    assert ledger["balances"] == %{
             @account => 1_000 - cap,
             "tenant:other|customer_credits" => 1_000
           }

    assert ledger["total_debited"] == %{@account => cap, "tenant:other|customer_credits" => 0}

    assert ledger["usage_event_ids"] ==
             Enum.sort(for {_, receipt} <- successes, do: receipt.usage_event_id)

    assert ledger["active_reservations"] == 0
  end

  test "the token ceiling and conflicting retries block dispatch before any extra debit", ctx do
    fund(ctx, @tenant, 1_000)
    pod = pod(ctx, 1)
    call = Map.put(spec("retry"), :idempotency_key, "one")
    blocked = fn -> flunk("unexpected dispatch") end

    assert {:error, :token_ceiling_exceeded} =
             execute(pod, Map.put(call, :max_token_ceiling, 1), blocked)

    assert [] = Outbox.all_attempts(outbox: pod.outbox)
    assert {:ok, result} = execute(pod, call)
    assert {:ok, ^result} = execute(pod, call, blocked)
    assert {:error, :conflict} = execute(pod, %{call | request_hash: "different"}, blocked)
    assert :ok = Broker.flush_all(pod.broker)
    ledger = reconcile(ctx)
    assert ledger["usage_event_ids"] == [result.usage_event_id]
    assert ledger["balances"][@account] == 999
  end

  test "the tightest ancestor limits the grant without starving a single affordable call", ctx do
    customer = @tenant ++ [%{kind: "customer", id: "c1"}]
    deployment = customer ++ [%{kind: "deployment", id: "d1"}]
    fund(ctx, @tenant, 500)
    fund(ctx, customer, 15)
    fund(ctx, deployment, 200)

    # 10% of the customer's 15 units cannot cover a 9-unit call.
    assert {:ok, %{granted_units: 9} = first} = reserve(ctx, deployment, @credits, 9)
    settle(ctx, first)
    assert {:ok, %{granted_units: 6} = last} = reserve(ctx, deployment, @credits, 6)
    settle(ctx, last)
    before = reconcile(ctx)

    assert before["balances"] == %{
             @account => 485,
             "tenant:t1/customer:c1|customer_credits" => 0,
             "tenant:t1/customer:c1/deployment:d1|customer_credits" => 185
           }

    assert {:error, :insufficient_funds} = reserve(ctx, deployment, @credits, 1)
    assert reconcile(ctx) == before
  end

  test "credits, execution budget and provider exposure exhaust independently", ctx do
    dimensions = [{@credits, 4}, {"execution_budget", 6}, {"provider_cash_exposure", 8}]
    for {kind, units} <- dimensions, do: fund(ctx, @tenant, units, kind)
    initial = reconcile(ctx)["balances"]

    final =
      Enum.reduce(dimensions, initial, fn {kind, units}, remaining ->
        assert {:ok, %{granted_units: ^units} = grant} = reserve(ctx, @tenant, kind, units)
        settle(ctx, grant)
        assert {:error, :insufficient_funds} = reserve(ctx, @tenant, kind, 1)
        expected = Map.put(remaining, "tenant:t1|#{kind}", 0)
        assert reconcile(ctx)["balances"] == expected
        expected
      end)

    assert Enum.all?(Map.values(final), &(&1 == 0))
    assert reconcile(ctx)["total_debited"] == initial
  end

  test "infra retries roll up the highest CPU reading for each activation", ctx do
    events =
      for {{activation, cpu}, i} <- Enum.with_index([{"a", 21}, {"b", 15}, {"a", 7}, {"b", 20}]) do
        %{
          usage_event_id: "infra-#{i}",
          subjects: @tenant,
          session_id: "session",
          actor_uid: "actor",
          activation_id: activation,
          infra: %{cpu_ms: cpu}
        }
      end

    assert :ok = GRPC.emit_usage(events, ctx.rpc)
    assert :ok = GRPC.emit_usage(events, ctx.rpc)
    ledger = reconcile(ctx)
    assert ledger["usage_event_count"] == 4
    assert ledger["infra_cpu_by_activation"] == %{"actor:a" => 21, "actor:b" => 20}
    assert Enum.sum(Map.values(ledger["infra_cpu_by_activation"])) == 41
  end

  test "recovery accepts a committed final after the broker loses its acknowledgement", ctx do
    fund(ctx, @tenant, 1_000)
    assert {:ok, grant} = reserve(ctx, @tenant, @credits, 5)
    pod = pod(ctx, 1)
    opts = [outbox: pod.outbox]

    registration = %{
      reservation_id: grant.reservation_id,
      fencing_epoch: grant.fencing_epoch,
      settle_seq: 1,
      authorized_through_units: 5,
      unresolved_attempt_ids: ["attempt"],
      unresolved_worst_case_units: %{"attempt" => 5}
    }

    assert {:ok, _} = GRPC.settle(registration, ctx.rpc)

    attempt =
      Map.merge(registration, %{attempt_id: "attempt", subjects: @tenant, worst_case_units: 5})

    event = %{
      usage_event_id: "usage",
      attempt_id: "attempt",
      subjects: @tenant,
      actor_uid: "actor",
      activation_id: "activation",
      session_id: "session",
      trace_id: "trace",
      tokens: %{model: "mock", output_tokens: 1}
    }

    :ok = Outbox.record_attempt(attempt, opts)
    :ok = Outbox.complete_attempt("attempt", 3, event, opts)

    # Commit sequence 2 and discard the response before acknowledging the journal.
    final = %{
      reservation_id: grant.reservation_id,
      fencing_epoch: grant.fencing_epoch,
      settle_seq: 2,
      authorized_through_units: 5,
      spent_units: 3,
      usage_events: [event],
      final: true
    }

    assert {:ok, %{final: true}} = GRPC.settle(final, ctx.rpc)
    assert {:ok, %{recovered: 1}} = Broker.recover_outbox(pod.broker)
    assert Outbox.recovery_state(opts) == {%{}, []}
    assert {:ok, %{recovered: 0}} = Broker.recover_outbox(pod.broker)
    ledger = reconcile(ctx)
    assert ledger["usage_event_ids"] == ["usage"]
    assert ledger["total_debited"][@account] == 3
    assert ledger["balances"][@account] == 997
  end

  test "a fenced crash replays the durable attempt once and releases only the unapproved grant",
       ctx do
    fund(ctx, @tenant, 1_000)
    # A killed broker cannot disconnect a channel supervised by the gRPC application.
    {:ok, channel} = GRPC.connect(ctx.rpc)
    on_exit(fn -> Stub.disconnect(channel) end)
    first = pod(ctx, 1, watermark_step_units: 10, adapter_opts: [channel: channel] ++ ctx.rpc)

    assert {:ok, receipt} =
             execute(first, spec("crash", 7), fn ->
               assert [%{status: :in_flight, worst_case_units: 7}] =
                        Outbox.pending_attempts(outbox: first.outbox)

               admin(ctx, "outage", %{down: true})
               {:ok, :response, 7}
             end)

    assert [%{status: :finished, reservation_id: id} = attempt] =
             Outbox.pending_attempts(outbox: first.outbox)

    assert attempt.attempt_id == receipt.attempt_id

    for pid <- [first.broker, first.outbox] do
      ref = Process.monitor(pid)
      Process.exit(pid, :kill)
      assert_receive {:DOWN, ^ref, :process, ^pid, :killed}, 5_000
    end

    admin(ctx, "outage", %{down: false})
    admin(ctx, "fence", %{reservation_id: id})
    admin(ctx, "expire", %{reservation_id: id})
    held = reconcile(ctx)
    assert held["balances"][@account] == 990
    assert held["total_debited"][@account] == 0
    assert held["usage_event_count"] == 0

    fresh = pod(ctx, 1)
    assert {:ok, %{recovered: 1, late_debits: 1}} = Broker.recover_outbox(fresh.broker)
    assert [] = Outbox.pending_attempts(outbox: fresh.outbox)
    assert {:ok, %{recovered: 0}} = Broker.recover_outbox(fresh.broker)
    ledger = reconcile(ctx)
    assert ledger["usage_event_ids"] == [receipt.usage_event_id]
    assert ledger["total_debited"][@account] == 7
    assert ledger["jti_spent"] == %{"crash" => 7}
    assert ledger["balances"] == held["balances"]
    assert ledger["active_reservations"] == 0
  end

  test "SIGTERM rejects new calls, settles completed work and holds open attempts", ctx do
    fund(ctx, @tenant, 1_000)
    pod = pod(ctx, 1, adapter: ObservedLedger, adapter_opts: [observer: self()] ++ ctx.rpc)
    assert {:ok, finished} = execute(pod, spec("drain", 3))
    parent = self()

    task =
      Task.async(fn ->
        execute(pod, spec("drain", 5), fn ->
          send(parent, {:dispatched, self()})

          receive do
            :finish -> {:ok, :response, 5}
          end
        end)
      end)

    assert_receive {:dispatched, upstream}, 5_000
    open = Enum.find(Outbox.pending_attempts(outbox: pod.outbox), &(&1.status == :in_flight))
    assert [id] = Outbox.in_flight_attempt_ids(open.reservation_id, outbox: pod.outbox)
    assert {:ok, %{unresolved_attempts: [^id]}} = Broker.drain(pod.broker)

    assert_receive {:final,
                    %{unresolved_attempt_ids: [^id], spent_units: 3, authorized_through_units: 8}}

    assert {:error, :draining} =
             execute(pod, spec("new"), fn -> flunk("dispatched while draining") end)

    ledger = reconcile(ctx)
    assert ledger["usage_event_ids"] == [finished.usage_event_id]
    assert ledger["total_debited"][@account] == 3
    assert ledger["balances"][@account] == 1_000 - 3 - 5
    assert ledger["active_reservations"] == 0
    send(upstream, :finish)
    assert {:ok, %{attempt_id: ^id} = late} = Task.await(task, 5_000)
    assert reconcile(ctx)["balances"] == ledger["balances"]

    # After fencing, the late debit must convert the hold without another deduction.
    admin(ctx, "fence", %{reservation_id: open.reservation_id})
    assert {:ok, _} = Broker.recover_outbox(pod.broker)
    assert [] = Outbox.pending_attempts(outbox: pod.outbox)
    recovered = reconcile(ctx)
    assert recovered["balances"] == ledger["balances"]
    assert recovered["total_debited"][@account] == 8

    assert recovered["usage_event_ids"] ==
             Enum.sort([finished.usage_event_id, late.usage_event_id])
  end

  test "zero fallback rejects every call beyond the acknowledged watermark during an outage",
       ctx do
    fund(ctx, @tenant, 1_000)
    pod = pod(ctx, 1, watermark_step_units: 2)
    call = spec("outage", 2)
    assert {:ok, first} = execute(pod, call)
    admin(ctx, "outage", %{down: true})
    before = reconcile(ctx)

    for attempt <- [call, spec("fresh")] do
      assert {:error, :ledger_unavailable} =
               execute(pod, attempt, fn -> flunk("unfunded dispatch") end)
    end

    assert reconcile(ctx) == before
    assert [%{attempt_id: id}] = Outbox.all_attempts(outbox: pod.outbox)
    assert id == first.attempt_id

    admin(ctx, "outage", %{down: false})
    assert {:ok, second} = execute(pod, call)
    assert :ok = Broker.flush_all(pod.broker)
    ledger = reconcile(ctx)
    assert ledger["total_debited"][@account] == 4
    assert ledger["balances"][@account] == 996
    assert ledger["usage_event_ids"] == Enum.sort([first.usage_event_id, second.usage_event_id])
    assert ledger["active_reservations"] == 0
  end

  @tag timeout: 120_000
  test "10,000 calls reconcile every broker receipt and spent unit with the ledger", ctx do
    fund(ctx, @tenant, 1_000_000)
    # Independent journals let the filesystem group concurrent durable writes.
    pods = for i <- 1..20, do: pod(ctx, i, watermark_step_units: 100)

    tasks =
      for pod <- pods do
        Task.async(fn ->
          call = spec(pod.holder)

          receipts =
            for _ <- 1..500 do
              assert {:ok, receipt} = execute(pod, call)
              receipt
            end

          assert :ok = Broker.flush_all(pod.broker)
          assert [] = Outbox.pending_attempts(outbox: pod.outbox)
          receipts
        end)
      end

    receipts = tasks |> Task.await_many(110_000) |> List.flatten()
    event_ids = Enum.map(receipts, & &1.usage_event_id)
    spent = Enum.sum_by(receipts, & &1.charged_units)
    assert spent == 10_000
    assert MapSet.size(MapSet.new(event_ids)) == 10_000
    ledger = reconcile(ctx)
    assert ledger["usage_event_count"] == 10_000
    assert ledger["usage_event_ids"] == Enum.sort(event_ids)
    assert ledger["total_debited"] == %{@account => spent}
    assert ledger["balances"] == %{@account => 1_000_000 - spent}
    assert ledger["active_reservations"] == 0
  end

  defp reserve(ctx, path, kind, minimum) do
    GRPC.reserve(
      %{
        request_id: "req-#{System.unique_integer([:positive])}",
        subjects: path,
        holder_id: "holder-1",
        unit_kind: kind,
        cost_basis: @basis,
        requested_units: 100,
        min_units: minimum,
        ttl_seconds: 60
      },
      ctx.rpc
    )
  end

  defp settle(ctx, grant) do
    assert {:ok, %{final: true}} =
             GRPC.settle(
               %{
                 reservation_id: grant.reservation_id,
                 fencing_epoch: grant.fencing_epoch,
                 settle_seq: 1,
                 authorized_through_units: grant.granted_units,
                 spent_units: grant.granted_units,
                 final: true
               },
               ctx.rpc
             )
  end

  defp fund(ctx, subjects, balance, kind \\ @credits) do
    admin(ctx, "account", %{
      subjects: subjects,
      unit_kind: kind,
      balance: balance,
      outstanding_cap: balance,
      strategy: "bucket"
    })
  end

  defp reconcile(ctx), do: admin(ctx, "reconcile", nil)

  defp admin(ctx, path, payload) do
    request =
      if payload do
        Finch.build(
          :post,
          ctx.admin <> path,
          [{"content-type", "application/json"}],
          Jason.encode!(payload)
        )
      else
        Finch.build(:get, ctx.admin <> path)
      end

    assert {:ok, %{status: 200, body: body}} = Finch.request(request, __MODULE__.Client)
    Jason.decode!(body)
  end

  defp claims(jti, cap) do
    %{
      jti: jti,
      tenant_id: "t1",
      subjects: @tenant,
      session_id: "session",
      actor_uid: "actor",
      activation_id: "activation",
      request_id: "req-#{jti}",
      trace_id: "trace",
      limits: [%{unit_kind: @credits, max_units: cap}],
      exp: System.system_time(:second) + 300
    }
  end

  defp pod(ctx, i, options \\ []) do
    holder = "holder-#{i}"
    dir = Path.join(ctx.tmp_dir, holder)

    outbox =
      start_supervised!({Outbox, name: nil, data_dir: dir}, id: make_ref(), restart: :temporary)

    opts = [
      name: nil,
      holder_id: holder,
      outbox: outbox,
      keys_server: ctx.keys,
      adapter: GRPC,
      adapter_opts: ctx.rpc,
      outage_fallback_units: 0,
      ttl_seconds: 120,
      bucket_target_units: 1_000,
      watermark_step_units: 1
    ]

    broker =
      start_supervised!({Broker, Keyword.merge(opts, options)},
        id: make_ref(),
        restart: :temporary
      )

    %{broker: broker, holder: holder, outbox: outbox}
  end

  defp spec(jti, units \\ 1) do
    %{
      claims: claims(jti, 10_000),
      estimated_units: units,
      cost_basis: @basis,
      request_hash: "same"
    }
  end

  defp execute(pod, spec, upstream \\ nil) do
    upstream = upstream || fn -> {:ok, :response, spec.estimated_units} end
    Broker.execute_call(spec, upstream, server: pod.broker)
  end
end
