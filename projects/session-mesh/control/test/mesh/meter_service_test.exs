defmodule Mesh.Meter.ServiceTest do
  use ExUnit.Case, async: true
  import Mesh.TestSupport
  alias Mesh.Adapter.Stub
  alias Mesh.{Metrics, RouteSync, Router, StreamProxy}
  alias Mesh.Ingress.Hostname
  alias Mesh.Meter.{Broker, Outbox}

  @moduletag :tmp_dir
  @budget 10_000
  @cash "provider_cash_exposure"

  defmodule Ledger do
    @moduledoc """
    The rules of a ledger that grants one provider call per reservation: an
    exact grant, one registered attempt, and usage before a release.
    """
    use GenServer
    @behaviour Mesh.Meter.Adapter

    def start_link(budget), do: GenServer.start_link(__MODULE__, budget)

    @doc "The next calls of one method: :down never arrives, :lost loses the reply."
    def script(ledger, method, faults), do: GenServer.call(ledger, {:script, method, faults})
    def outage(ledger, down), do: GenServer.call(ledger, {:outage, down})
    def refuse(ledger, refuse), do: GenServer.call(ledger, {:refuse, refuse})
    def expire(ledger), do: GenServer.call(ledger, :expire)
    def totals(ledger), do: GenServer.call(ledger, :totals)

    @impl Mesh.Meter.Adapter
    def reserve(request, opts), do: GenServer.call(opts[:ledger], {:rpc, :reserve, request, opts})
    @impl Mesh.Meter.Adapter
    def settle(request, opts), do: GenServer.call(opts[:ledger], {:rpc, :settle, request, opts})
    @impl Mesh.Meter.Adapter
    def emit_usage(_, _), do: :ok

    @impl GenServer
    def init(budget) do
      {:ok,
       %{
         budget: budget,
         reservations: %{},
         requests: %{},
         events: [],
         script: %{},
         outage: false,
         refuse: false
       }}
    end

    @impl GenServer
    def handle_call({:script, method, faults}, _, state),
      do: {:reply, :ok, put_in(state.script[method], faults)}

    def handle_call({:outage, down}, _, state), do: {:reply, :ok, %{state | outage: down}}
    def handle_call({:refuse, refuse}, _, state), do: {:reply, :ok, %{state | refuse: refuse}}

    def handle_call(:expire, _, state) do
      expired =
        Map.new(state.reservations, fn {id, r} ->
          {id, if(r.final, do: r, else: %{r | final: true, expired: true})}
        end)

      {:reply, :ok, %{state | reservations: expired}}
    end

    def handle_call(:totals, _, state) do
      all = Map.values(state.reservations)

      totals = %{
        spent: Enum.sum_by(all, & &1.spent),
        held: held(state),
        open: Enum.count(all, &(not &1.final)),
        events: Enum.reverse(state.events),
        reservations: length(all)
      }

      {:reply, totals, state}
    end

    def handle_call({:rpc, method, request, opts}, _, state) do
      {fault, script} = List.pop_at(state.script[method] || [], 0)
      state = put_in(state.script[method], script)

      if state.outage or fault == :down do
        {:reply, {:error, :unavailable}, state}
      else
        {reply, state} = answer(method, request, opts, state)
        {:reply, if(fault == :lost, do: {:error, :timeout}, else: reply), state}
      end
    end

    defp held(state) do
      Enum.sum(
        for {_, r} <- state.reservations, not r.final or r.unresolved, do: r.granted - r.spent
      )
    end

    defp answer(:reserve, request, opts, state) do
      true = is_binary(opts[:charge_token])
      spent = Enum.sum_by(Map.values(state.reservations), & &1.spent)
      units = request.min_units

      case state.requests[request.request_id] do
        {^request, grant} ->
          {{:ok, grant}, state}

        # Like a grant whose only slot is busy: it stops only new work.
        nil when state.refuse == :new_work and not is_map_key(request, :incurred) ->
          {{:error, :insufficient_funds}, state}

        nil when state.refuse == true or units > state.budget - spent ->
          {{:error, :insufficient_funds}, state}

        nil ->
          if units > state.budget - spent - held(state) do
            {{:error, :insufficient_funds}, state}
          else
            id = "r-#{map_size(state.reservations) + 1}"
            ends = System.system_time(:millisecond) + request.ttl_seconds * 1000

            grant = %{
              reservation_id: id,
              fencing_epoch: 1,
              granted_units: units,
              expires_at_ms: ends
            }

            reservation = %{
              granted: units,
              ends: ends,
              seq: 0,
              spent: 0,
              authorized: 0,
              attempt: nil,
              unresolved: false,
              final: false,
              expired: false,
              last: nil
            }

            state = put_in(state.reservations[id], reservation)
            {{:ok, grant}, put_in(state.requests[request.request_id], {request, grant})}
          end

        _ ->
          {{:error, :conflict}, state}
      end
    end

    defp answer(:settle, q, _, state) do
      case state.reservations[q.reservation_id] do
        nil ->
          {{:error, :not_found}, state}

        r ->
          {reply, r} = settle_one(q, Map.delete(q, :settle_seq), r, state)
          recorded? = match?({:ok, _}, reply) and r.last == Map.delete(q, :settle_seq)
          new = if recorded?, do: q.usage_events -- state.events, else: []
          reply = if r.expired and match?({:ok, _}, reply), do: {:error, :fenced}, else: reply
          state = put_in(state.reservations[q.reservation_id], r)
          {reply, %{state | events: new ++ state.events}}
      end
    end

    defp settle_one(q, payload, r, state) do
      same? = payload == r.last

      cond do
        r.final and q.final and same? and q.settle_seq > r.seq ->
          ack(%{r | seq: q.settle_seq})

        q.settle_seq <= r.seq and not same? and (q.settle_seq == r.seq or q.usage_events != []) ->
          {{:error, :conflict}, r}

        q.settle_seq <= r.seq ->
          ack(r)

        r.final and q.usage_events == [] ->
          if q.spent_units == r.spent and q.authorized_through_units == r.authorized,
            do: ack(r),
            else: {{:error, :invalid_settlement}, r}

        valid?(q, r, state) ->
          ack(%{
            r
            | seq: q.settle_seq,
              spent: q.spent_units,
              authorized: q.authorized_through_units,
              attempt: r.attempt || List.first(q.unresolved_attempt_ids),
              unresolved: q.unresolved_attempt_ids != [],
              final: r.final or q.final,
              last: payload
          })

        true ->
          {{:error, :invalid_settlement}, r}
      end
    end

    defp valid?(q, r, state) do
      taken = for {id, %{attempt: a}} <- state.reservations, id != q.reservation_id, do: a

      counters? =
        q.spent_units >= r.spent and q.spent_units <= q.authorized_through_units and
          q.authorized_through_units <= r.granted

      case {q.unresolved_attempt_ids, q.usage_events} do
        {[id], []} ->
          counters? and q.spent_units == 0 and q.authorized_through_units == r.granted and
            q.unresolved_worst_case_units == %{id => r.granted} and
            ((is_nil(r.attempt) and not q.final and id not in taken) or r.attempt == id)

        {[], [event]} ->
          counters? and q.authorized_through_units == r.authorized and r.unresolved and
            event.attempt_id == r.attempt and is_binary(event.tokens.model)

        {[], []} ->
          counters? and q.authorized_through_units == r.authorized and not r.unresolved and
            q.spent_units == r.spent

        _ ->
          false
      end
    end

    defp ack(r) do
      reply = %{
        settle_seq: r.seq,
        authorized_through_units: r.authorized,
        final: r.final,
        expires_at_ms: r.ends
      }

      {{:ok, reply}, r}
    end
  end

  setup %{tmp_dir: dir, line: line} do
    %{opts: opts} = mesh(Module.concat(__MODULE__, "T#{line}"))
    Stub.put_token(opts[:stub], "broker.jwt.sig", principal("broker", "broker"))
    Stub.put_token(opts[:stub], "other.jwt.sig", principal("foreign-broker", "broker", "other"))
    Stub.put_token(opts[:stub], "edge.jwt.sig", principal("edge", "edge"))
    Stub.put_token(opts[:stub], "foreign-edge.jwt.sig", principal("edge", "edge", "other"))

    meter = %{
      enabled: true,
      charge_token_mint_zones: ["broker"],
      charge_handle_admit_zones: ["edge"]
    }

    opts = update_in(opts[:config].extensions.meter, &Map.merge(&1, meter))
    ledger = start_supervised!({Ledger, @budget})
    ctx = %{opts: opts, ledger: ledger, dir: dir}
    start(ctx)
    ctx
  end

  defp start(%{opts: opts} = ctx) do
    start_supervised!({Outbox, name: opts[:meter_outbox], data_dir: ctx.dir})

    start_supervised!(
      {Broker,
       name: opts[:meter_broker],
       holder_id: "pod",
       outbox: opts[:meter_outbox],
       keys_server: opts[:keys_server],
       metrics_table: opts[:metrics_table],
       bucket_pct: 10,
       adapter: Ledger,
       adapter_opts: [ledger: ctx.ledger]}
    )
  end

  defp restart(ctx, signal \\ :kill) do
    for id <- [Broker, Outbox] do
      if signal == :kill do
        name = if id == Broker, do: :meter_broker, else: :meter_outbox
        pid = Process.whereis(ctx.opts[name])
        ref = Process.monitor(pid)
        Process.exit(pid, :kill)
        assert_receive {:DOWN, ^ref, :process, ^pid, _}, 5_000
      end

      stop_supervised(id)
    end

    start(ctx)
  end

  defp call(changes \\ %{}) do
    Map.merge(
      %{
        subjects: [
          %{kind: "tenant", id: "t"},
          %{kind: "atespace", id: "space"},
          %{kind: "actor", id: "turn-1"},
          %{kind: "actor_uid", id: "uid-1"}
        ],
        unit_kind: @cash,
        estimated_units: 1_000,
        request_id: "call-1",
        actor_uid: "uid-1",
        activation_id: "uid-1",
        session_id: "turn-1",
        trace_id: "trace-1",
        cost_basis: %{model: "claude-sonnet", credential_source: "anthropic"},
        ttl_seconds: 3_600
      },
      changes
    )
  end

  defp post(ctx, action, body, token \\ "broker.jwt.sig") do
    body = if is_binary(body), do: body, else: Jason.encode!(body)
    conn = Plug.Test.conn(:post, "/.mesh/meter/#{action}", body)
    conn = %{conn | req_headers: [{"authorization", "Bearer " <> token}]} |> Router.call(ctx.opts)
    assert conn.status == 404 or Plug.Conn.get_resp_header(conn, "cache-control") == ["no-store"]
    {conn.status, if(conn.resp_body == "", do: nil, else: Jason.decode!(conn.resp_body))}
  end

  defp admit(ctx, changes \\ %{}) do
    assert {200, %{"allowed" => true} = admission} = post(ctx, :admit, call(changes))
    admission
  end

  defp totals(ctx), do: Ledger.totals(ctx.ledger)
  defp recover(ctx), do: Broker.recover_outbox(ctx.opts[:meter_broker])
  defp journal(ctx), do: Outbox.recovery_state(server: ctx.opts[:meter_outbox])
  defp charges(ctx), do: Outbox.charges(server: ctx.opts[:meter_outbox])
  defp metrics(ctx), do: Metrics.render(metrics_table: ctx.opts[:metrics_table])

  test "a call without token counts is admitted and settled in two requests", ctx do
    now = System.system_time(:second)

    # The process of the first request ends before the second request.
    admission = Task.await(Task.async(fn -> admit(ctx) end))
    assert %{"granted_units" => 1_000, "attempt_id" => id, "handle" => handle} = admission
    assert admission["expires_at"] in (now + 3_599)..(now + 3_605)
    assert Base.url_decode64!(handle, padding: false) == "#{node()}/#{id}"
    assert %{held: 1_000, spent: 0, open: 1} = totals(ctx)

    assert {_, [%{attempt_id: ^id, status: :in_flight, worst_case_units: 1_000} = attempt]} =
             journal(ctx)

    assert attempt.workload_asserted == false
    assert attempt.tenant_id == "t"

    tokens = %{input_tokens: 10, output_tokens: 5, cached_tokens: 4, reasoning_tokens: 2}
    settle = %{handle: handle, actual_units: 400, tokens: tokens}
    receipt = %{"attempt_id" => id, "status" => "settled", "charged_units" => 400, "overage_units" => 0}
    assert {200, ^receipt} = post(ctx, :settle, settle)

    assert %{held: 0, spent: 400, open: 0, events: [event]} = totals(ctx)
    assert event.tokens == Map.put(tokens, :model, "claude-sonnet")
    assert event.attempt_id == id
    assert {event.actor_uid, event.session_id, event.trace_id} == {"uid-1", "turn-1", "trace-1"}
    assert journal(ctx) == {%{}, []}

    # A retry gets the same receipt, and another cost does not change the first.
    assert {200, ^receipt} = post(ctx, :settle, settle)
    assert {200, ^receipt} = post(ctx, :settle, %{attempt_id: id, actual_units: 400})
    assert {409, _} = post(ctx, :settle, %{settle | actual_units: 401})
    assert {409, _} = post(ctx, :settle, %{handle: handle, uncertain: true})
    assert {409, _} = post(ctx, :admit, call())
    assert %{held: 0, spent: 400, reservations: 1} = totals(ctx)

    body = metrics(ctx)
    assert body =~ ~s(session_mesh_meter_admissions_total{result="ok"} 1\n)
    assert body =~ ~s(session_mesh_meter_admissions_total{result="conflict"} 1\n)
    assert body =~ ~s(session_mesh_meter_settlements_total{result="ok"} 3\n)
    assert body =~ ~s(session_mesh_meter_units_spent_total{unit_kind="#{@cash}"} 400\n)
  end

  test "an attempt ends without a cost, and an uncertain call keeps its estimate", ctx do
    unused = admit(ctx)
    assert {200, receipt} = post(ctx, :settle, %{handle: unused["handle"], actual_units: nil})
    assert %{"status" => "settled", "charged_units" => 0} = receipt
    assert %{held: 0, spent: 0, open: 0} = totals(ctx)

    lost = admit(ctx, %{request_id: "call-2"})
    settle = %{handle: lost["handle"], uncertain: true}
    assert {200, receipt} = post(ctx, :settle, settle)
    assert %{"status" => "uncertain", "charged_units" => 1_000} = receipt
    assert {200, ^receipt} = post(ctx, :settle, settle)
    assert {409, _} = post(ctx, :settle, %{handle: lost["handle"], actual_units: 5})
    assert %{held: 1_000, spent: 0, open: 0} = totals(ctx)
    assert journal(ctx) == {%{}, []}
    assert metrics(ctx) =~ ~s(session_mesh_meter_settlements_total{result="uncertain"} 2\n)
  end

  test "a cost above the estimate becomes a second charge", ctx do
    admission = admit(ctx)
    settle = %{handle: admission["handle"], actual_units: 1_750, tokens: %{input_tokens: 9}}
    assert {200, receipt} = post(ctx, :settle, settle)
    assert %{"charged_units" => 1_000, "overage_units" => 750} = receipt
    assert %{held: 0, spent: 1_750, open: 0, events: [first, second]} = totals(ctx)
    assert first.tokens == %{input_tokens: 9, model: "claude-sonnet"}
    # The token counts belong to the first event only.
    assert second.tokens == %{model: "claude-sonnet"}
    assert second.attempt_id != first.attempt_id
    assert charges(ctx) == []

    assert {200, ^receipt} = post(ctx, :settle, settle)
    assert %{spent: 1_750, reservations: 2} = totals(ctx)
    body = metrics(ctx)
    assert body =~ ~s(session_mesh_meter_overage_units_total{unit_kind="#{@cash}"} 750\n)
    assert body =~ ~s(session_mesh_meter_units_spent_total{unit_kind="#{@cash}"} 1750\n)
    assert body =~ "session_mesh_meter_overage_pending 0\n"
  end

  test "a limit on new work does not stop an overage charge", ctx do
    admission = admit(ctx)
    :ok = Ledger.refuse(ctx.ledger, :new_work)
    assert {402, _} = post(ctx, :admit, call(%{request_id: "call-2"}))

    settle = %{handle: admission["handle"], actual_units: 1_300}
    assert {200, %{"overage_units" => 300}} = post(ctx, :settle, settle)
    assert %{spent: 1_300, held: 0, open: 0} = totals(ctx)
    assert charges(ctx) == []
  end

  test "a refused or lost overage charge survives a restart and lands once", ctx do
    admission = admit(ctx)
    :ok = Ledger.refuse(ctx.ledger, true)
    settle = %{handle: admission["handle"], actual_units: 1_300}
    assert {200, %{"overage_units" => 300}} = post(ctx, :settle, settle)
    assert %{spent: 1_000, held: 0} = totals(ctx)
    assert [%{units: 300, reservation_id: nil}] = charges(ctx)
    assert metrics(ctx) =~ "session_mesh_meter_overage_pending 1\n"

    restart(ctx)
    :ok = Ledger.refuse(ctx.ledger, false)

    # Each step loses its reply once, after the ledger has done the work.
    :ok = Ledger.script(ctx.ledger, :reserve, [:lost])
    assert {:ok, _} = recover(ctx)
    assert %{spent: 1_000, held: 300, reservations: 2} = totals(ctx)
    :ok = Ledger.script(ctx.ledger, :settle, [:lost])
    assert {:ok, _} = recover(ctx)
    assert [%{reservation_id: "r-2"}] = charges(ctx)
    restart(ctx)
    :ok = Ledger.script(ctx.ledger, :settle, [nil, :lost])
    assert {:ok, _} = recover(ctx)
    assert %{spent: 1_300, held: 0} = totals(ctx)
    assert [_] = charges(ctx)

    assert {:ok, _} = recover(ctx)
    assert charges(ctx) == []
    assert %{spent: 1_300, held: 0, open: 0, reservations: 2, events: [_, _]} = totals(ctx)
    assert {200, %{"overage_units" => 300}} = post(ctx, :settle, settle)
    assert %{spent: 1_300} = totals(ctx)
  end

  test "an overage whose lease ended before its registration gets a new reservation", ctx do
    admission = admit(ctx)
    :ok = Ledger.script(ctx.ledger, :settle, [nil, :down])
    assert {200, _} = post(ctx, :settle, %{handle: admission["handle"], actual_units: 1_300})
    assert [%{reservation_id: "r-2"}] = charges(ctx)
    :ok = Ledger.expire(ctx.ledger)

    assert {:ok, _} = recover(ctx)
    assert [%{reservation_id: nil}] = charges(ctx)
    assert {:ok, _} = recover(ctx)
    assert charges(ctx) == []
    assert %{spent: 1_300, held: 0, reservations: 3} = totals(ctx)
  end

  test "a settlement during an outage is durable and lands once after a crash", ctx do
    admission = admit(ctx)
    settle = %{handle: admission["handle"], actual_units: 250}
    :ok = Ledger.outage(ctx.ledger, true)
    assert {200, %{"charged_units" => 250}} = post(ctx, :settle, settle)
    assert %{spent: 0, held: 1_000} = totals(ctx)

    restart(ctx)
    :ok = Ledger.outage(ctx.ledger, false)
    # The journal alone answers a retry that comes before the recovery.
    assert {200, %{"charged_units" => 250}} = post(ctx, :settle, settle)
    assert {409, _} = post(ctx, :settle, %{settle | actual_units: 251})
    assert {:ok, _} = recover(ctx)
    assert %{spent: 250, held: 0, open: 0, events: [_]} = totals(ctx)
    assert journal(ctx) == {%{}, []}
  end

  test "a new process of the owner settles an attempt that an old one admitted", ctx do
    crashed = admit(ctx)
    restart(ctx)

    # The replayed request finds its attempt in the journal.
    assert admit(ctx)["attempt_id"] == crashed["attempt_id"]
    assert {409, _} = post(ctx, :admit, call(%{estimated_units: 999}))

    assert {200, %{"charged_units" => 700}} =
             post(ctx, :settle, %{handle: crashed["handle"], actual_units: 700})

    assert %{spent: 700, held: 0, open: 0} = totals(ctx)

    # A normal stop holds the open attempt as uncertain. Its late cost replaces
    # the hold.
    drained = admit(ctx, %{request_id: "call-2"})
    restart(ctx, :shutdown)
    assert %{spent: 700, held: 1_000, open: 0} = totals(ctx)

    assert {200, %{"charged_units" => 300}} =
             post(ctx, :settle, %{handle: drained["handle"], actual_units: 300})

    assert %{spent: 1_000, held: 0} = totals(ctx)
    assert journal(ctx) == {%{}, []}

    assert {:ok, _} = Broker.drain(ctx.opts[:meter_broker])
    assert {503, %{"error" => "draining"}} = post(ctx, :admit, call(%{request_id: "call-3"}))
  end

  test "an unanswered admission gives back what the ledger may hold", ctx do
    broker = Process.whereis(ctx.opts[:meter_broker])

    for {method, faults, n} <- [{:reserve, [:lost], 1}, {:settle, [:lost], 2}] do
      :ok = Ledger.script(ctx.ledger, method, faults)

      assert {503, %{"error" => "ledger_unavailable"}} =
               post(ctx, :admit, call(%{request_id: "lost-#{n}"}))

      assert %{held: 1_000, spent: 0} = totals(ctx)
      # The caller cannot know whether its request took effect.
      assert {404, _} = post(ctx, :settle, %{idempotency_key: "lost-#{n}"})

      release_now(broker)
      assert {:ok, _} = recover(ctx)
      assert %{held: 0, spent: 0, open: 0, reservations: ^n} = totals(ctx)
    end

    assert %{workers: workers} = :sys.get_state(broker)
    assert workers == %{}
    assert journal(ctx) == {%{}, []}
  end

  # Skip the backoff of the only worker that has something to give back.
  defp release_now(broker) do
    for {_, %{pid: pid}} <- :sys.get_state(broker).workers do
      :sys.replace_state(pid, fn state ->
        %{state | releases: Enum.map(state.releases, &%{&1 | due: 0 - 0xFFFFFFFFFFFF})}
      end)
    end
  end

  test "a refusal, an outage and a bad request have different answers", ctx do
    assert {402, refusal} = post(ctx, :admit, call(%{estimated_units: @budget + 1}))

    assert refusal == %{
             "allowed" => false,
             "reason" => "budget_exceeded",
             "error" => "insufficient_funds"
           }

    :ok = Ledger.outage(ctx.ledger, true)
    assert {503, %{"error" => "ledger_unavailable"}} = post(ctx, :admit, call())
    :ok = Ledger.outage(ctx.ledger, false)

    for bad <- [
          "{",
          "[]",
          "null",
          call(%{tenant_id: "other"}),
          call(%{charge_token: "chosen"}),
          call(%{workload_asserted: true}),
          call(%{estimated_units: 0}),
          call(%{estimated_units: 1.5}),
          call(%{estimated_units: nil}),
          call(%{unit_kind: "req_per_sec"}),
          call(%{request_id: "two words"}),
          call(%{request_id: nil}),
          call(%{ttl_seconds: 3_601}),
          call(%{subjects: []}),
          call(%{subjects: [%{kind: "tenant", id: "other"}]}),
          call(%{cost_basis: nil}),
          call(%{cost_basis: %{}}),
          call(%{cost_basis: %{model: "two words"}}),
          call(%{cost_basis: %{model: "m", price: 1}}),
          call(%{cost_basis: %{model: "m", credential_source: "a@example.test"}}),
          # One count has no meaning, and other units have no ceiling in cash.
          call(%{cost_basis: %{model: "m", input_tokens_est: 5}}),
          call(%{cost_basis: %{model: "m", input_tokens_est: 5, max_output_tokens: -1}}),
          call(%{unit_kind: "customer_credits"})
        ] do
      assert {400, %{"error" => _}} = post(ctx, :admit, bad)
    end

    counted = %{model: "m", input_tokens_est: 5, max_output_tokens: 5}
    assert %{"allowed" => true} = admission = admit(ctx, %{cost_basis: counted})

    for bad <- [
          "{",
          "null",
          %{},
          %{actual_units: 1},
          %{handle: "no"},
          %{handle: Base.url_encode64("no-separator", padding: false)},
          %{handle: admission["handle"], attempt_id: "other"},
          %{attempt_id: "two words"},
          %{idempotency_key: 7},
          %{handle: admission["handle"], units: 1},
          %{handle: admission["handle"], actual_units: -1},
          %{handle: admission["handle"], actual_units: "1"},
          %{handle: admission["handle"], uncertain: "yes"},
          %{handle: admission["handle"], actual_units: 1, uncertain: true},
          %{handle: admission["handle"], tokens: %{input_tokens: -1}},
          %{handle: admission["handle"], tokens: %{prompt: 1}}
        ] do
      assert {400, %{"error" => _}} = post(ctx, :settle, bad)
    end

    # An unknown node is no reason to make an atom, and a retry can succeed.
    stranger = Base.url_encode64("nobody@example/#{admission["attempt_id"]}", padding: false)
    assert {503, %{"error" => "owner_unavailable"}} = post(ctx, :settle, %{handle: stranger})
    assert_raise ArgumentError, fn -> String.to_existing_atom("nobody" <> "@example") end

    assert {404, _} = post(ctx, :settle, %{attempt_id: "unknown"})
    assert {200, _} = post(ctx, :settle, %{idempotency_key: "call-1", actual_units: 1})
    assert %{spent: 1, held: 0} = totals(ctx)

    :ok = stop_supervised(Broker)
    assert {503, _} = post(ctx, :admit, call(%{request_id: "call-9"}))
    assert {503, _} = post(ctx, :settle, %{handle: admission["handle"]})
  end

  test "only a listed service reaches the attempts of its own tenant", ctx do
    admission = admit(ctx)
    settle = %{handle: admission["handle"], actual_units: 1}
    assert {404, _} = post(ctx, :settle, settle, "other.jwt.sig")

    for {action, body} <- [admit: call(), settle: settle] do
      assert {401, _} = post(ctx, action, body, "unknown")
      assert {403, _} = post(ctx, action, body, "a")
      assert {403, _} = post(ctx, action, "{", "a")
      assert {413, _} = post(ctx, action, String.duplicate(" ", 70_000))
      off = update_in(ctx.opts[:config].extensions.meter, &%{&1 | enabled: false})
      assert {404, nil} = post(off, action, body)
    end

    # Another tenant has its own keys.
    subjects = [%{kind: "tenant", id: "other"}]
    assert {200, other} = post(ctx, :admit, call(%{subjects: subjects}), "other.jwt.sig")
    assert other["attempt_id"] != admission["attempt_id"]
    assert {200, _} = post(ctx, :settle, settle)
    assert %{spent: 1, held: 1_000} = totals(ctx)
  end

  test "concurrent copies of one request share one reservation", ctx do
    copies = for _ <- 1..20, do: Task.async(fn -> post(ctx, :admit, call()) end)
    replies = Task.await_many(copies)
    assert [{200, %{"handle" => handle}}] = Enum.uniq(replies)
    settle = %{handle: handle, actual_units: 1_100}
    copies = for _ <- 1..20, do: Task.async(fn -> post(ctx, :settle, settle) end)
    assert [{200, %{"overage_units" => 100}}] = Enum.uniq(Task.await_many(copies))
    assert %{spent: 1_100, held: 0, reservations: 2, events: [_, _]} = totals(ctx)
  end

  # An open ingress stream of the user to an actor, as the proxy registers it.
  defp stream(ctx, handle, user \\ principal("a", "client"), changes \\ %{}) do
    proxy = ctx.opts[:stream_proxy]

    if !Process.whereis(proxy) do
      start_supervised!({RouteSync, Keyword.put(ctx.opts, :name, ctx.opts[:route_sync])})
      start_supervised!({StreamProxy, Keyword.put(ctx.opts, :name, proxy)})
    end

    route =
      Map.merge(
        %{
          route_id: Hostname.mint_route_id(),
          shard: "dev",
          tenant_id: "t",
          owner_actor_id: "app",
          owner_actor_uid: "uid-app",
          owner_zone: "reviewer",
          activation_id: "w:uid-app:1",
          runtime_ref: "space/app",
          upstream_url: "http://127.0.0.1:1",
          interstitial_enabled: false
        },
        changes
      )

    {:ok, route} = RouteSync.put_route(route, ctx.opts)
    test = self()

    # A cut kills the process that owns the stream.
    owner =
      spawn(fn ->
        send(test, {:open, GenServer.call(proxy, {:open, route, user, nil, handle})})
        Process.sleep(:infinity)
      end)

    on_exit(fn -> Process.exit(owner, :kill) end)
    assert_receive {:open, {:ok, id}}, 1_000
    %{id: id, route: route}
  end

  defp handle_call(changes \\ %{}) do
    Map.merge(
      %{
        charge_handle: "handle-1",
        actor_uid: "uid-app",
        activation_id: "uid-app",
        session_id: "forged-session",
        trace_id: "trace-1",
        unit_kind: @cash,
        estimated_units: 1_000,
        request_id: "app-1",
        cost_basis: %{model: "vendor/model", credential_source: "gateway"},
        ttl_seconds: 3_600
      },
      changes
    )
  end

  test "a charge handle charges the user and the actor of its stream", ctx do
    stream(ctx, "handle-1")
    assert {200, %{"allowed" => true} = one} = post(ctx, :admit, handle_call(), "edge.jwt.sig")
    assert {_, [attempt]} = journal(ctx)

    digest_a = Base.url_encode64(:crypto.hash(:sha256, "a"), padding: false)
    user_a = "h_" <> String.slice(digest_a, 0, 32)

    assert attempt.subjects == [
             %{kind: "tenant", id: "t"},
             %{kind: "atespace", id: "space"},
             %{kind: "user", id: user_a},
             %{kind: "actor", id: "app"},
             %{kind: "actor_uid", id: "uid-app"}
           ]

    # The activation of the route has another alphabet, so the next one counts.
    assert {attempt.actor_uid, attempt.activation_id, attempt.session_id, attempt.trace_id} ==
             {"uid-app", "uid-app", "app", "trace-1"}

    settle = %{handle: one["handle"], actual_units: 250}
    assert {200, %{"charged_units" => 250}} = post(ctx, :settle, settle, "edge.jwt.sig")
    assert %{spent: 250, held: 0} = totals(ctx)

    # A lost answer of the admission leaves only the key.
    assert {200, _} = post(ctx, :admit, handle_call(%{request_id: "app-2"}), "edge.jwt.sig")
    settle = %{idempotency_key: "app-2"}
    assert {200, %{"charged_units" => 0}} = post(ctx, :settle, settle, "edge.jwt.sig")
    assert %{spent: 250, held: 0} = totals(ctx)

    # The settlement needs no open stream.
    assert {200, last} = post(ctx, :admit, handle_call(%{request_id: "app-3"}), "edge.jwt.sig")
    :ok = StreamProxy.expire_lease(ctx.opts[:stream_proxy])
    settle = %{handle: last["handle"], uncertain: true}
    assert {200, %{"status" => "uncertain"}} = post(ctx, :settle, settle, "edge.jwt.sig")
  end

  test "every user ID is hashed consistently without namespace overlap", ctx do
    id = "first.last@example.test"
    stream(ctx, "handle-1", principal(id, "client"))
    assert {200, _} = post(ctx, :admit, handle_call(), "edge.jwt.sig")
    assert {_, [attempt]} = journal(ctx)
    digest = Base.url_encode64(:crypto.hash(:sha256, id), padding: false)
    user = "h_" <> String.slice(digest, 0, 32)
    assert %{kind: "user", id: user} in attempt.subjects

    # A literal actor_id equal to another user's digest hashes to a distinct ID.
    stream(ctx, "handle-2", principal(user, "client"))
    assert {200, _} = post(ctx, :admit, handle_call(%{charge_handle: "handle-2", request_id: "app-2"}), "edge.jwt.sig")
    assert {_, attempts} = journal(ctx)
    second = Enum.find(attempts, &(&1.request_id == "app-2"))
    digest2 = Base.url_encode64(:crypto.hash(:sha256, user), padding: false)
    user2 = "h_" <> String.slice(digest2, 0, 32)
    assert user2 != user
    assert %{kind: "user", id: user2} in second.subjects
  end

  test "an exhausted budget refuses a call with a charge handle", ctx do
    stream(ctx, "handle-1")
    :ok = Ledger.refuse(ctx.ledger, true)

    assert {402, %{"allowed" => false, "reason" => "budget_exceeded"}} =
             post(ctx, :admit, handle_call(), "edge.jwt.sig")
  end

  test "a charge handle is refused outside its stream, actor and tenant", ctx do
    refused = fn changes, token ->
      assert {403, %{"error" => "invalid_charge_handle"}} =
               post(ctx, :admit, handle_call(changes), token)
    end

    # No proxy runs yet.
    refused.(%{}, "edge.jwt.sig")
    %{route: route} = stream(ctx, "handle-1")
    refused.(%{charge_handle: "handle-2"}, "edge.jwt.sig")
    refused.(%{actor_uid: "uid-other"}, "edge.jwt.sig")
    refused.(%{actor_uid: nil}, "edge.jwt.sig")
    refused.(%{}, "foreign-edge.jwt.sig")

    for {ref, i} <- Enum.with_index(["local", "space/app/extra", "space/", "a b/app"]) do
      stream(ctx, "bad-#{i}", principal("a", "client"), %{runtime_ref: ref})
      refused.(%{charge_handle: "bad-#{i}"}, "edge.jwt.sig")
    end

    # The same handle works until the stream ends.
    assert {200, _} = post(ctx, :admit, handle_call(), "edge.jwt.sig")
    {:ok, _} = RouteSync.revoke_route("t", route.route_id, ctx.opts)
    refused.(%{request_id: "app-2"}, "edge.jwt.sig")

    %{id: id} = stream(ctx, "handle-3")
    :ok = GenServer.call(ctx.opts[:stream_proxy], {:close, id})
    refused.(%{charge_handle: "handle-3", request_id: "app-3"}, "edge.jwt.sig")
    assert %{reservations: 1} = totals(ctx)
  end

  test "a zone for charge handles cannot state who pays or get a token", ctx do
    stream(ctx, "handle-1")
    subjects = call().subjects
    without = Map.delete(handle_call(), :charge_handle)

    for body <- [call(), without, Map.put(without, :subjects, subjects)] do
      assert {403, %{"error" => "forbidden"}} = post(ctx, :admit, body, "edge.jwt.sig")
    end

    for token <- ["edge.jwt.sig", "broker.jwt.sig"],
        {bad, error} <- [
          {%{subjects: subjects}, "subjects_not_allowed"},
          {%{subjects: nil}, "subjects_not_allowed"},
          {%{charge_handle: ""}, "malformed_charge_handle"},
          {%{charge_handle: nil}, "malformed_charge_handle"},
          {%{charge_handle: 7}, "malformed_charge_handle"},
          {%{charge_handle: String.duplicate("a", 129)}, "malformed_charge_handle"}
        ] do
      assert {400, %{"error" => ^error}} = post(ctx, :admit, handle_call(bad), token)
    end

    claims = call() |> Map.take(~w(subjects actor_uid activation_id session_id request_id trace_id)a)
    claims = Map.put(claims, :limits, [%{unit_kind: @cash, max_units: 1}])
    assert {403, _} = post(ctx, "charge-token", claims, "edge.jwt.sig")
    assert {200, _} = post(ctx, "charge-token", claims)
    assert {403, _} = post(ctx, :admit, handle_call(), "a")
    assert %{reservations: 0} = totals(ctx)

    # The list is empty by default.
    off = update_in(ctx.opts[:config].extensions.meter, &%{&1 | charge_handle_admit_zones: []})
    assert {403, _} = post(off, :admit, handle_call(), "edge.jwt.sig")
  end

  test "handle zones and mint zones cannot settle the attempts of each other", ctx do
    stream(ctx, "handle-1")
    mine = admit(ctx, %{request_id: "same"})
    body = handle_call(%{request_id: "same"})
    assert {200, theirs} = post(ctx, :admit, body, "edge.jwt.sig")
    assert mine["attempt_id"] != theirs["attempt_id"]

    for {attempt, token} <- [{mine, "edge.jwt.sig"}, {theirs, "broker.jwt.sig"}],
        ids <- [Map.take(attempt, ["handle"]), Map.take(attempt, ["attempt_id"])] do
      assert {404, _} = post(ctx, :settle, Map.put(ids, "actual_units", 0), token)
    end

    assert %{held: 2_000, spent: 0} = totals(ctx)
    settle = %{idempotency_key: "same", actual_units: 10}
    assert {200, %{"attempt_id" => id}} = post(ctx, :settle, settle, "edge.jwt.sig")
    assert id == theirs["attempt_id"]
    assert {200, %{"attempt_id" => id}} = post(ctx, :settle, settle)
    assert id == mine["attempt_id"]
    assert %{held: 0, spent: 20} = totals(ctx)
  end
end
