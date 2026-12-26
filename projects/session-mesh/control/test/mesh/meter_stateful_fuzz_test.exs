defmodule Mesh.Meter.StatefulFuzzTest do
  @moduledoc """
  Seeded random histories for two broker replicas and one model ledger.

  A history is a list of plain commands. Each command is valid in each state, so
  a shorter list is a history too. That lets the test shrink a failure:

      seed -> commands -> replay against a reference model -> shrink on failure

  The reference model knows what each caller was told. After each command the
  ledger must hold or have charged what these answers promise. At the end the
  ledger comes back, both brokers recover and drain, and the books must be equal.

  A failure prints its seed and the shortest list of commands that still fails.
  Put that list into a regression test below. MESH_METER_FUZZ_SEEDS sets the
  number of seeds, and MESH_METER_FUZZ_SEED the first one.
  """
  use ExUnit.Case, async: false
  alias Mesh.Meter.{Broker, ChargeToken, Outbox}

  @moduletag :tmp_dir
  @moduletag :capture_log
  @moduletag timeout: 180_000

  @cash "provider_cash_exposure"
  @subjects ["a", "b", "c"]
  @replicas [:r1, :r2]
  @seeds 300
  @wait 5_000
  # Answers to an admission whose ledger calls can fail.
  @unsure [:ledger_unavailable, :insufficient_funds, :invalid_settlement, :fenced, :conflict]

  defmodule Books do
    @moduledoc """
    The rules of the live cash ledger (homelab/broker-meter/bridge.go): one exact
    grant for each reservation, one registered attempt that no other reservation
    can take, and a late charge only against the hold of that attempt.

    Each fault belongs to one subject. :down drops the request, :lost applies it
    and drops the reply, and :expire ends the lease.
    """
    use GenServer
    @behaviour Mesh.Meter.Adapter

    def start_link(funded), do: GenServer.start_link(__MODULE__, funded)

    @impl Mesh.Meter.Adapter
    def reserve(request, opts), do: rpc(:reserve, request, opts)
    @impl Mesh.Meter.Adapter
    def settle(request, opts), do: rpc(:settle, request, opts)
    @impl Mesh.Meter.Adapter
    def emit_usage(_, _), do: :ok

    defp rpc(method, request, opts),
      do: GenServer.call(opts[:books], {:rpc, method, request}, :infinity)

    def ask(books, request), do: GenServer.call(books, request)
    def view(books), do: ask(books, :view)

    @impl GenServer
    def init(funded) do
      {:ok,
       %{
         funded: funded,
         reservations: %{},
         requests: %{},
         attempts: %{},
         refused: MapSet.new(),
         down: MapSet.new(),
         stalled: MapSet.new(),
         script: %{},
         parked: []
       }}
    end

    @impl GenServer
    def handle_call({:rpc, method, q}, from, state) do
      subject = subject(method, q, state)

      if MapSet.member?(state.stalled, subject),
        do: {:noreply, %{state | parked: state.parked ++ [{subject, from, method, q}]}},
        else: {:noreply, answer(state, from, method, q, subject)}
    end

    def handle_call(request, _, state) do
      {reply, state} = control(request, state)
      {:reply, reply, state}
    end

    defp control(:view, state) do
      paths = Map.keys(state.funded)

      accounts =
        for path <- paths, into: %{} do
          own = for {_, r} <- state.reservations, path in r.paths, do: r

          {path,
           %{
             funded: state.funded[path],
             used: Enum.sum_by(own, &used/1),
             spent: Enum.sum_by(own, & &1.spent)
           }}
        end

      view = Map.take(state, [:reservations, :attempts, :refused])
      {Map.merge(view, %{accounts: accounts, parked: length(state.parked)}), state}
    end

    defp control({:healthy?, subject}, state) do
      faults = for {{^subject, _}, [_ | _]} <- state.script, do: subject
      down? = MapSet.member?(state.down, subject) or MapSet.member?(state.stalled, subject)
      {faults == [] and not down?, state}
    end

    defp control({:down, subject, true}, state),
      do: {:ok, update_in(state.down, &MapSet.put(&1, subject))}

    defp control({:down, subject, false}, state),
      do: {:ok, update_in(state.down, &MapSet.delete(&1, subject))}

    defp control({:script, subject, method, faults}, state),
      do: {:ok, put_in(state.script[{subject, method}], faults)}

    defp control({:stall, subject}, state),
      do: {:ok, update_in(state.stalled, &MapSet.put(&1, subject))}

    defp control({:unstall, subject}, state) do
      {ready, parked} = Enum.split_with(state.parked, &(elem(&1, 0) == subject))
      state = %{state | parked: parked, stalled: MapSet.delete(state.stalled, subject)}

      {:ok,
       Enum.reduce(ready, state, fn {_, from, method, q}, state ->
         answer(state, from, method, q, subject)
       end)}
    end

    defp control({:fund, units}, state),
      do: {:ok, update_in(state.funded, &Map.new(&1, fn {path, n} -> {path, n + units} end))}

    defp control({:expire, attempt}, state) do
      case state.attempts[attempt] do
        nil -> {:ok, state}
        id -> {:ok, expire(state, id)}
      end
    end

    # The leases of these claims end.
    defp control({:lapse, jtis}, state) do
      ids = for {id, r} <- state.reservations, r.jti in jtis, do: id
      {:ok, Enum.reduce(ids, state, &expire(&2, &1))}
    end

    defp subject(:reserve, q, _), do: List.last(q.subjects).id

    defp subject(:settle, q, state) do
      with %{subject: subject} <- state.reservations[q.reservation_id], do: subject
    end

    defp answer(state, from, method, q, subject) do
      {fault, rest} = List.pop_at(Map.get(state.script, {subject, method}, []), 0)
      state = put_in(state.script[{subject, method}], rest)

      {reply, state} =
        if fault == :down or MapSet.member?(state.down, subject) do
          {{:error, :unavailable}, state}
        else
          state =
            if fault == :expire and method == :settle,
              do: expire(state, q.reservation_id),
              else: state

          case {fault, handle(method, q, state)} do
            {:lost, {_, state}} ->
              {{:error, :timeout}, state}

            {:expire, {{:ok, %{granted_units: _} = grant} = reply, state}} ->
              {reply, expire(state, grant.reservation_id)}

            {_, answer} ->
              answer
          end
        end

      GenServer.reply(from, reply)
      state
    end

    # A registered attempt holds its grant until its usage arrives.
    def used(r), do: if(r.final and not r.unresolved, do: r.spent, else: r.granted)

    defp expire(state, id) do
      case state.reservations[id] do
        %{final: false} = r ->
          put_in(state.reservations[id], %{r | final: true, epoch: r.epoch + 1})

        _ ->
          state
      end
    end

    defp handle(:reserve, q, state) do
      fingerprint = Map.delete(q, :ttl_seconds)
      claimed = for {_, r} <- state.reservations, r.jti == q.jti, do: r
      paths = q.subjects |> Enum.map(& &1.id) |> Enum.scan(&"#{&2}/#{&1}")
      units = q.min_units

      free? = fn path ->
        own = for {_, r} <- state.reservations, path in r.paths, do: used(r)
        Enum.sum(own) + units <= state.funded[path]
      end

      case state.requests[q.request_id] do
        {^fingerprint, grant} ->
          {{:ok, grant}, state}

        {_, _} ->
          {{:error, :conflict}, state}

        nil ->
          if Enum.sum_by(claimed, &used/1) + units <= q.jti_cap and Enum.all?(paths, free?) do
            open(q, fingerprint, paths, state)
          else
            {{:error, :insufficient_funds}, update_in(state.refused, &MapSet.put(&1, q.jti))}
          end
      end
    end

    defp handle(:settle, q, state) do
      with %{} = r <- state.reservations[q.reservation_id],
           %{} = r <- settle(q, Map.delete(q, :settle_seq), r, state) do
        state = put_in(state.reservations[q.reservation_id], r)
        state = if r.attempt, do: put_in(state.attempts[r.attempt], q.reservation_id), else: state

        ack = %{
          settle_seq: r.seq,
          authorized_through_units: r.authorized,
          final: r.final,
          expires_at_ms: r.ends
        }

        {if(r.epoch > 1, do: {:error, :fenced}, else: {:ok, ack}), state}
      else
        nil -> {{:error, :not_found}, state}
        error -> {error, state}
      end
    end

    defp open(q, fingerprint, paths, state) do
      id = "r-#{map_size(state.reservations) + 1}"
      ends = System.system_time(:millisecond) + q.ttl_seconds * 1_000

      grant = %{
        reservation_id: id,
        fencing_epoch: 1,
        granted_units: q.min_units,
        expires_at_ms: ends
      }

      reservation = %{
        jti: q.jti,
        subject: List.last(q.subjects).id,
        paths: paths,
        hash: q.request_hash,
        granted: q.min_units,
        ends: ends,
        epoch: 1,
        seq: 0,
        spent: 0,
        authorized: 0,
        attempt: nil,
        unresolved: false,
        final: false,
        last: nil
      }

      state = put_in(state.reservations[id], reservation)
      {{:ok, grant}, put_in(state.requests[q.request_id], {fingerprint, grant})}
    end

    defp settle(q, payload, r, state) do
      same? = payload == r.last
      old? = r.seq != 0 and q.settle_seq <= r.seq

      cond do
        r.final and q.final and same? and q.settle_seq > r.seq ->
          %{r | seq: q.settle_seq}

        old? and not same? and (q.settle_seq == r.seq or q.usage_events != []) ->
          {:error, :conflict}

        old? ->
          r

        r.final and q.usage_events == [] ->
          held? = q.unresolved_attempt_ids == [] or (r.unresolved and held(q) == [r.attempt])

          if held? and {q.spent_units, q.authorized_through_units} == {r.spent, r.authorized},
            do: r,
            else: {:error, :invalid_settlement}

        q.settle_seq > 0 and q.spent_units >= r.spent and
          q.spent_units <= q.authorized_through_units and
          q.authorized_through_units >= r.authorized and q.authorized_through_units <= r.granted ->
          advance(q, payload, r, state)

        true ->
          {:error, :invalid_settlement}
      end
    end

    defp held(q), do: q.unresolved_attempt_ids

    defp advance(q, payload, r, state) do
      next = %{
        r
        | seq: q.settle_seq,
          spent: q.spent_units,
          authorized: q.authorized_through_units,
          final: r.final or q.final,
          last: payload
      }

      exact? = q.authorized_through_units == r.authorized

      case {held(q), q.usage_events} do
        {[id], []} ->
          full? =
            q.spent_units == 0 and q.authorized_through_units == r.granted and
              q.unresolved_worst_case_units == %{id => r.granted}

          cond do
            r.final or not full? -> {:error, :invalid_settlement}
            r.unresolved and r.attempt == id -> next
            r.attempt != nil or q.final -> {:error, :invalid_settlement}
            is_map_key(state.attempts, id) -> {:error, :conflict}
            true -> %{next | attempt: id, unresolved: true}
          end

        {[], [%{attempt_id: id}]} when exact? and r.unresolved and id == r.attempt ->
          %{next | unresolved: false}

        {[], []} when exact? and not r.unresolved and q.spent_units == r.spent ->
          next

        _ ->
          {:error, :invalid_settlement}
      end
    end
  end

  setup %{tmp_dir: dir} do
    %{dir: dir, keys_server: start_supervised!({Mesh.Keys, name: nil})}
  end

  test "random histories conserve the spend of each subject", ctx do
    first = env("MESH_METER_FUZZ_SEED", 1)
    seeds = first..(first + env("MESH_METER_FUZZ_SEEDS", @seeds) - 1)
    options = [max_concurrency: 8, timeout: :infinity]

    results =
      seeds
      |> Task.async_stream(&{&1, replay(ctx, history(&1))}, options)
      |> Enum.map(&elem(&1, 1))

    # Shrink the first failure only, because the others often have one cause.
    with {seed, {:error, failure}} <- Enum.find(results, &match?({_, {:error, _}}, &1)) do
      failed = for {seed, {:error, _}} <- results, do: seed
      history = history(seed)
      fails = fn commands -> failure(replay(ctx, %{history | commands: commands})) end
      {commands, failure} = shrink(history.commands, failure, fails)

      flunk("""
      seed #{seed} fails (all failed seeds: #{inspect(failed, limit: :infinity)})
      #{failure}
      compact: #{history.compact}, commands: #{inspect(commands, pretty: true, limit: :infinity)}
      """)
    end

    # A history that never leaves the common path proves nothing.
    seen = for {_, {:ok, seen}} <- results, item <- seen, into: MapSet.new(), do: item

    for item <- [
          {:admit, :ok},
          {:admit, :draining},
          {:settle, :uncertain},
          {:settle, :overage},
          {:settle, :settled},
          {:settle, :conflict},
          {:settle, :not_found},
          :waited,
          :retried_after_crash | for(reason <- @unsure -- [:fenced], do: {:admit, reason})
        ] do
      assert item in seen, "no history had #{inspect(item)}"
    end
  end

  test "a failure shrinks to the commands that cause it" do
    fails = fn commands -> if [3, 7] -- commands == [], do: "both" end
    assert shrink(Enum.to_list(1..40), "first", fails) == {[3, 7], "both"}
  end

  test "a stalled ledger never delays the calls of another subject", ctx do
    for seed <- 1..8 do
      :rand.seed(:exsss, {seed, 1, 1})
      world = boot(ctx, 256)
      %{broker: broker} = world.replicas.r1
      # The stall meets the calls of subject a in different steps.
      before = for i <- 1..4, do: {i, admit!(world, broker, "a-#{i}", "a", 100)}
      :ok = Books.ask(world.books, {:stall, "a"})

      stuck =
        for {i, id} <- before do
          outcome = %{actual_units: Enum.random([0, 40, 100, 180])}
          pause = :rand.uniform(4)

          Task.async(fn ->
            Process.sleep(pause)
            if rem(i, 2) == 0, do: send_admit(world, broker, "a-new-#{i}", "a", 10)
            Broker.settle_attempt(id, outcome, broker: broker, tenant_id: "t")
          end)
        end

      calls =
        for i <- 1..12 do
          subject = Enum.random(["b", "c"])
          outcome = %{actual_units: Enum.random([0, 5, 10, 25])}
          pause = :rand.uniform(6)

          Task.async(fn ->
            Process.sleep(pause)
            id = admit!(world, broker, "free-#{i}", subject, 10)
            Broker.settle_attempt(id, outcome, broker: broker, tenant_id: "t")
          end)
        end

      assert Enum.all?(Task.await_many(calls, @wait), &match?({:ok, %{status: :settled}}, &1))
      assert Enum.all?(stuck, &is_nil(Task.yield(&1, 0)))
      assert Books.view(world.books).parked > 0
      :ok = Books.ask(world.books, {:unstall, "a"})
      Task.await_many(stuck, @wait)
    end
  end

  # Each list is a shrunk failure of the broker before its repair.
  describe "regressions" do
    # The recovery held the open call with sequence 3 and lost the reply. The late
    # cost used sequence 3 again, and the ledger refused it for good.
    test "a cost lands after a recovery that lost its reply", ctx do
      replay!(ctx, [
        {:admit, :r1, 1, "a", 100, 1},
        {:restart, :r1, :kill},
        {:fault, "a", :settle, [:lost]},
        {:recover, :r1},
        {:settle, :r1, 1, {:pct, 40}}
      ])
    end

    # The journal compared only the part of the cost below the estimate.
    test "another overage is a conflict after a restart too", ctx do
      for first <- [100, 150] do
        replay!(ctx, [
          {:admit, :r1, 1, "a", 100, 1},
          {:settle, :r1, 1, {:pct, first}},
          {:restart, :r1, :kill},
          {:settle, :r1, 1, {:pct, 200}},
          {:settle, :r1, 1, {:pct, first}}
        ])
      end
    end

    # Only the worker knew the reservation, and its next try was seconds away.
    test "a stop gives back the hold of an admission without an answer", ctx do
      for {method, stop} <- [
            {:reserve, [{:restart, :r1, :shutdown}]},
            {:settle, [{:restart, :r1, :shutdown}]},
            {:settle, [{:drain, :r1}, {:restart, :r1, :shutdown}]}
          ] do
        replay!(ctx, [
          {:fault, "a", method, [:lost]},
          {:admit, :r1, 1, "a", 100, 1} | stop
        ])
      end
    end

    # The ledger keeps a registered call after its lease. The broker stopped at
    # the end of the lease, or at the first answer that named it.
    test "the end of a lease does not keep the hold of an unanswered admission", ctx do
      replay!(ctx, [
        {:fault, "a", :settle, [:lost, :ok, :lost]},
        {:admit, :r1, 1, "a", 100, 1},
        {:expire, 1}
      ])

      world = boot(ctx, 256)
      %{broker: broker} = world.replicas.r1
      :ok = Books.ask(world.books, {:script, "a", :settle, [:lost]})
      spec = %{spec(world, "k-1", "a", 100, 1) | ttl_seconds: 1}
      assert {:error, :ledger_unavailable} = Broker.admit_attempt(spec, broker: broker)
      :ok = Books.ask(world.books, {:expire, id(1)})
      assert Books.view(world.books).accounts["t"].used == 100
      assert :ok = Broker.flush_all(broker)
      assert Books.view(world.books).accounts["t"].used == 0
    end
  end

  defp replay!(ctx, commands) do
    for compact <- [1, 256] do
      if message = failure(replay(ctx, %{compact: compact, commands: commands})),
        do: flunk("compact: #{compact}, #{message}")
    end
  end

  defp failure({:ok, _}), do: nil
  defp failure({:error, message}), do: message

  defp env(name, default) do
    case System.get_env(name) do
      nil -> default
      text -> String.to_integer(text)
    end
  end

  ## Histories

  defp history(seed) do
    :rand.seed(:exsss, {seed, 0x5EED, 0xC0DE})
    size = 24 + :rand.uniform(16)
    {commands, _} = Enum.map_reduce(1..size, [], &command/2)
    %{compact: Enum.random([4, 256]), commands: commands}
  end

  defp command(_, sent) do
    replica = Enum.random(@replicas)
    subject = Enum.random(@subjects)
    admits = for {:admit, _, _, _, _, _} = c <- sent, do: c
    settles = for {:settle, _, _, _} = c <- sent, do: c
    key = if admits == [], do: 1, else: elem(Enum.random(admits), 2)

    command =
      case :rand.uniform(100) do
        n when n <= 28 ->
          {:admit, replica, :rand.uniform(14), subject, units(), 1}

        n when n <= 35 and admits != [] ->
          repeat(Enum.random(admits), replica)

        n when n <= 62 ->
          {:settle, replica, key, outcome()}

        n when n <= 69 and settles != [] ->
          put_elem(Enum.random(settles), 1, replica)

        n when n <= 72 ->
          {:outage, subject, true}

        n when n <= 76 ->
          {:outage, subject, false}

        n when n <= 81 ->
          faults = for _ <- 1..:rand.uniform(3), do: Enum.random([:ok, :down, :lost, :expire])
          {:fault, subject, Enum.random([:reserve, :settle, :settle]), faults}

        n when n <= 84 ->
          {:stall, subject}

        n when n <= 87 ->
          {:unstall, subject}

        n when n <= 89 ->
          {:expire, key}

        n when n <= 92 ->
          {:restart, replica, Enum.random([:kill, :kill, :shutdown])}

        n when n <= 94 ->
          {:recover, replica}

        95 ->
          {:drain, replica}

        96 ->
          {:flush, replica}

        97 ->
          {:sweep, replica}

        98 ->
          {:crash_workers, replica}

        _ ->
          {:fund, 200}
      end

    {command, [command | sent]}
  end

  # The same content, other content, or the same content at another replica.
  defp repeat({:admit, _, key, subject, units, trace} = first, replica) do
    case :rand.uniform(4) do
      1 -> {:admit, replica, key, subject, units, trace}
      2 -> put_elem(first, 5, trace + 1)
      _ -> first
    end
  end

  defp units, do: Enum.random([1, 7, 40, 100, 250, 400, 900])

  defp outcome do
    case :rand.uniform(10) do
      n when n <= 3 -> {:pct, 100}
      n when n <= 5 -> {:pct, :rand.uniform(100) - 1}
      n when n <= 8 -> {:pct, 100 + :rand.uniform(150)}
      9 -> :unused
      10 -> :uncertain
    end
  end

  # Drops ever smaller parts while the rest still fails.
  defp shrink(commands, failure, fails) do
    shrink(commands, failure, fails, max(div(length(commands), 2), 1), 400)
  end

  defp shrink(commands, failure, _, 0, _), do: {commands, failure}
  defp shrink(commands, failure, _, _, budget) when budget <= 0, do: {commands, failure}

  defp shrink(commands, failure, fails, size, budget) do
    starts = 0..(length(commands) - 1)//size

    smaller =
      Enum.find_value(starts, fn start ->
        rest = Enum.take(commands, start) ++ Enum.drop(commands, start + size)
        if message = fails.(rest), do: {rest, message}
      end)

    budget = budget - Enum.count(starts)

    case smaller do
      nil -> shrink(commands, failure, fails, div(size, 2), budget)
      {rest, message} -> shrink(rest, message, fails, min(size, max(length(rest), 1)), budget)
    end
  end

  ## Replay

  # The history owns its brokers and kills some of them, so it has a process.
  defp replay(ctx, history) do
    {pid, ref} =
      spawn_monitor(fn ->
        Process.flag(:trap_exit, true)
        result = run(ctx, history)
        {:links, links} = Process.info(self(), :links)
        for pid <- links, is_pid(pid), do: Process.exit(pid, :kill)
        exit({:replayed, result})
      end)

    receive do
      {:DOWN, ^ref, :process, ^pid, {:replayed, result}} -> result
      {:DOWN, ^ref, :process, ^pid, reason} -> {:error, "the history ended: #{inspect(reason)}"}
    after
      60_000 ->
        Process.exit(pid, :kill)
        {:error, "the history does not end"}
    end
  end

  defp run(ctx, history) do
    Process.put(:seen, MapSet.new())
    world = boot(ctx, history.compact)

    world =
      for {command, i} <- Enum.with_index(history.commands, 1), reduce: world do
        world ->
          Process.put(:step, "command #{i}, #{inspect(command)}")
          command |> step(world) |> check()
      end

    Process.put(:step, "the end")
    finish(world)
    {:ok, Process.get(:seen)}
  rescue
    error -> {:error, "#{Process.get(:step)}: #{Exception.message(error)}"}
  catch
    kind, reason -> {:error, "#{Process.get(:step)}: #{inspect({kind, reason})}"}
  end

  defp seen(item), do: Process.put(:seen, MapSet.put(Process.get(:seen), item))

  # keys has each admitted key: its owner, its content and the last outcome that
  # a caller was told. lost has the claims whose hold only a dead process knew.
  defp boot(ctx, compact) do
    funded = Map.new(@subjects, &{"t/#{&1}", 1_000})
    {:ok, books} = Books.start_link(Map.put(funded, "t", 2_400))

    world = %{
      dir: Path.join(ctx.dir, "#{System.unique_integer([:positive])}"),
      keys_server: ctx.keys_server,
      compact: compact,
      books: books,
      replicas: %{},
      stalled: [],
      pending: [],
      keys: %{},
      lost: []
    }

    Enum.reduce(@replicas, world, &start(&2, &1))
  end

  defp start(world, replica) do
    {:ok, outbox} =
      Outbox.start_link(
        name: nil,
        data_dir: Path.join(world.dir, "#{replica}"),
        compact_threshold: world.compact
      )

    {:ok, broker} =
      Broker.start_link(
        name: nil,
        holder_id: "pod-#{replica}",
        outbox: outbox,
        keys_server: world.keys_server,
        adapter: Books,
        # A stall must outlast no deadline, or the history depends on the clock.
        adapter_opts: [books: world.books, timeout: 120_000]
      )

    entry = %{broker: broker, outbox: outbox, gate: gate(broker), draining: false, failed: []}
    put_in(world.replicas[replica], entry)
  end

  # Forwards each call and tells the history, so calls that wait keep their order.
  defp gate(broker) do
    history = self()
    spawn_link(fn -> forward(broker, history) end)
  end

  defp forward(broker, history) do
    receive do
      {:"$gen_call", _, _} = call ->
        send(broker, call)
        send(history, :forwarded)
        forward(broker, history)
    end
  end

  defp submit(world, replica, fun) do
    gate = world.replicas[replica].gate

    task =
      Task.async(fn ->
        try do
          fun.(gate)
        catch
          :exit, _ -> :down
        end
      end)

    receive do
      :forwarded -> task
    after
      @wait -> flunk("no call reached the broker")
    end
  end

  defp await(task) do
    case Task.yield(task, @wait) do
      {:ok, reply} -> reply
      nil -> flunk("a call waits for something that no stall explains")
    end
  end

  ## Commands

  defp step({:admit, replica, k, subject, units, trace}, world) do
    waiting = for op <- world.pending, op.k == k, do: op

    # Two replicas that admit one key at the same time have no fixed winner.
    if Enum.any?(waiting, &(&1.replica != replica)) do
      world
    else
      view = Books.view(world.books)
      sure? = Books.ask(world.books, {:healthy?, subject})
      spec = spec(world, "k-#{k}", subject, units, trace)

      op = %{
        kind: :admit,
        replica: replica,
        k: k,
        subject: subject,
        units: units,
        content: {subject, units, trace},
        jti: spec.claims.jti,
        draining: world.replicas[replica].draining,
        # This copy gets the answer of the first one.
        joined: Enum.any?(waiting, &(&1.kind == :admit)),
        settling: Enum.any?(waiting, &(&1.kind == :settle)),
        fresh: fresh(view, sure?, world.keys[k], id(k), subject, units)
      }

      call(world, op, &Broker.admit_attempt(spec, broker: &1))
    end
  end

  defp step({:settle, via, k, outcome} = command, world) do
    known = world.keys[k] || Enum.find(world.pending, &(&1.kind == :admit and &1.k == k))
    replica = if known, do: known.replica, else: via
    units = cost(outcome, if(known, do: known.units, else: 100))

    outcome =
      if units == :uncertain, do: %{uncertain: true}, else: %{actual_units: unless(outcome == :unused, do: units)}

    settle = &Broker.settle_attempt(id(k), outcome, broker: &1, tenant_id: "t")

    # The service asks its own broker first, and then the broker that has it.
    if via != replica and not Enum.any?(world.pending, &(&1.k == k and &1.replica == via)) do
      assert await(submit(world, via, settle)) == {:error, :not_found}
    end

    op = %{
      kind: :settle,
      replica: replica,
      k: k,
      subject: known && known.subject,
      units: units,
      sure: known != nil and Books.ask(world.books, {:healthy?, known.subject}),
      command: put_elem(command, 1, replica)
    }

    call(world, op, settle)
  end

  defp step({:outage, subject, down?}, world), do: ask(world, {:down, subject, down?})
  defp step({:fault, subject, method, list}, world), do: ask(world, {:script, subject, method, list})
  defp step({:expire, k}, world), do: ask(world, {:expire, id(k)})
  defp step({:fund, units}, world), do: ask(world, {:fund, units})

  defp step({:stall, subject}, world) do
    world = ask(world, {:stall, subject})
    %{world | stalled: Enum.uniq([subject | world.stalled])}
  end

  defp step({:unstall, subject}, world) do
    world = ask(world, {:unstall, subject})
    world = %{world | stalled: List.delete(world.stalled, subject)}
    world = resolve(world, subject)
    if world.stalled == [], do: resolve(world, :all), else: world
  end

  defp step({:restart, replica, mode}, world) do
    # A normal stop waits for the ledger, and that has its own time limit.
    world = if mode == :shutdown, do: unstall(world), else: world
    entry = world.replicas[replica]
    clean? = mode == :shutdown and healthy?(world) and not entry.draining
    {mine, pending} = Enum.split_with(world.pending, &(&1.replica == replica))
    stop(entry, mode)
    admits = for %{kind: :admit, jti: jti} <- mine, do: jti

    keys =
      Map.new(world.keys, fn {k, key} ->
        {k, if(key.replica == replica, do: %{key | restarted: true}, else: key)}
      end)

    world = %{world | keys: keys, pending: pending}
    world = if clean?, do: world, else: %{world | lost: admits ++ entry.failed ++ world.lost}
    world = start(world, replica)

    {world, again} =
      Enum.reduce(mine, {world, []}, fn op, {world, again} ->
        case await(op.task) do
          :down when op.kind == :settle -> {world, again ++ [op.command]}
          :down -> {world, again}
          reply -> {judge(world, op, reply), again}
        end
      end)

    # A caller that gets no answer sends its outcome again.
    if again != [], do: seen(:retried_after_crash)
    Enum.reduce(again, world, &step/2)
  end

  defp step({:recover, replica}, world), do: call(world, whole(world, :recover, replica), &Broker.recover_outbox/1)
  defp step({:flush, replica}, world), do: call(world, whole(world, :flush, replica), &Broker.flush_all/1)

  defp step({:drain, replica}, world) do
    op = whole(world, :drain, replica)
    entry = world.replicas[replica]
    # A drain during an outage can leave a hold, and the stop after it is final.
    world = if op.sure, do: world, else: %{world | lost: entry.failed ++ world.lost}
    world = put_in(world.replicas[replica].draining, true)
    call(world, op, &Broker.drain/1)
  end

  defp step({:sweep, replica}, world) do
    %{broker: broker} = world.replicas[replica]
    send(broker, :sweep)
    if world.stalled == [], do: idle(broker), else: steady(world)
    world
  end

  defp step({:crash_workers, replica}, world) do
    if world.stalled == [] do
      %{broker: broker, failed: failed} = world.replicas[replica]
      idle(broker)
      for pid <- Map.keys(:sys.get_state(broker).pids), do: Process.exit(pid, :kill)
      until(fn -> :sys.get_state(broker).pids == %{} end)
      %{world | lost: failed ++ world.lost}
    else
      world
    end
  end

  defp whole(world, kind, replica) do
    sure? = healthy?(world) and world.pending == []
    %{kind: kind, replica: replica, k: nil, subject: nil, sure: sure?}
  end

  defp ask(world, request) do
    :ok = Books.ask(world.books, request)
    world
  end

  defp healthy?(world), do: Enum.all?(@subjects, &Books.ask(world.books, {:healthy?, &1}))
  defp unstall(world), do: Enum.reduce(world.stalled, world, &step({:unstall, &1}, &2))

  defp stop(entry, mode) do
    if mode == :kill do
      for pid <- [entry.gate, entry.broker, entry.outbox] do
        ref = Process.monitor(pid)
        Process.exit(pid, :kill)
        assert_receive {:DOWN, ^ref, :process, ^pid, _}, @wait
      end
    else
      :ok = GenServer.stop(entry.broker, :shutdown, 15_000)
      Process.exit(entry.gate, :kill)
      :ok = GenServer.stop(entry.outbox)
    end
  end

  # A call waits only for a stall of its own subject, or for an older call of its
  # key that waits. A call for the whole broker waits for each stall.
  defp call(world, op, fun) do
    older = op.k && Enum.find(world.pending, &(&1.k == op.k and &1.replica == op.replica))

    key = world.keys[op.k]
    # The broker answers for a call that it knows without a look at the content.
    known? = key != nil and key.replica == op.replica and not forgotten?(world, key)
    subject = if known?, do: key.subject, else: op.subject

    wait =
      cond do
        older -> older.wait
        is_nil(op.k) and world.stalled != [] -> :all
        subject in world.stalled -> subject
        true -> nil
      end

    op = Map.merge(op, %{wait: wait, task: submit(world, op.replica, fun)})

    if wait do
      seen(:waited)
      steady(world)
      %{world | pending: world.pending ++ [op]}
    else
      judge(world, op, await(op.task))
    end
  end

  defp resolve(world, wait) do
    {ready, pending} = Enum.split_with(world.pending, &(&1.wait == wait))
    Enum.reduce(ready, %{world | pending: pending}, &judge(&2, &1, await(&1.task)))
  end

  # The calls that wait have gone as far as the stall permits.
  defp steady(world, last \\ nil) do
    jobs = for {_, %{broker: broker}} <- world.replicas, do: :sys.get_state(broker).jobs
    now = {Books.view(world.books).parked, Enum.map(jobs, &Map.keys/1)}

    if now != last do
      Process.sleep(1)
      steady(world, now)
    end
  end

  defp idle(broker) do
    until(fn -> match?(%{recovery: nil, jobs: jobs} when jobs == %{}, :sys.get_state(broker)) end)
  end

  defp until(fun, left \\ @wait) do
    cond do
      fun.() ->
        :ok

      left == 0 ->
        flunk("the broker never comes to rest")

      true ->
        Process.sleep(1)
        until(fun, left - 1)
    end
  end

  ## The reference model

  defp id(k), do: Broker.attempt_id("t", "k-#{k}")

  defp cost(:uncertain, _), do: :uncertain
  defp cost(:unused, _), do: 0
  defp cost({:pct, pct}, estimate), do: div(estimate * pct, 100)
  defp cost({:units, units}, _), do: units

  # What a request for a new reservation can get.
  defp fresh(view, sure?, key, id, subject, units) do
    free = for path <- ["t", "t/#{subject}"], a = view.accounts[path], do: a.funded - a.used
    taken? = key != nil or is_map_key(view.attempts, id)

    cond do
      not sure? and taken? -> @unsure
      not sure? -> [:ok | @unsure]
      units > Enum.min(free) -> [:insufficient_funds]
      taken? -> [:conflict]
      true -> [:ok]
    end
  end

  defp judge(world, %{kind: :admit, k: k} = op, reply) do
    key = world.keys[k]
    tag = if match?({:ok, _}, reply), do: :ok, else: elem(reply, 1)
    seen({:admit, tag})
    allowed = admissions(world, op, key)
    assert tag in allowed, "admission #{k} got #{inspect(reply)}, not one of #{inspect(allowed)}"

    if tag == :insufficient_funds and not op.joined do
      assert MapSet.member?(Books.view(world.books).refused, op.jti), "no ledger refused #{k}"
    end

    case reply do
      {:ok, admission} ->
        assert %{attempt_id: id, granted_units: granted} = admission
        assert {id, granted} == {id(k), op.units}
        put_in(world.keys[k], opened(key, op))

      _ ->
        update_in(world.replicas[op.replica].failed, &[op.jti | &1])
    end
  end

  defp judge(world, %{kind: :settle, k: k} = op, reply) do
    key = world.keys[k]
    allowed = settlements(world, op, key)
    assert reply in allowed, "settlement #{k} got #{inspect(reply)}, not one of #{inspect(allowed)}"

    case reply do
      {:ok, receipt} ->
        seen({:settle, if(receipt.overage_units > 0, do: :overage, else: receipt.status)})
        soft? = op.units == :uncertain and (not op.sure or key.soft)
        put_in(world.keys[k], %{key | status: op.units, soft: soft?})

      {:error, reason} ->
        seen({:settle, reason})
        world
    end
  end

  defp judge(world, %{kind: :recover}, reply) do
    assert {:ok, %{recovered: _, late_debits: _}} = reply
    world
  end

  defp judge(world, %{kind: :flush, sure: sure?}, reply) do
    assert reply == :ok or (not sure? and reply == {:error, :ledger_unavailable})
    world
  end

  defp judge(world, %{kind: :drain, sure: sure?, replica: replica}, reply) do
    assert {:ok, %{unresolved_attempts: unresolved}} = reply
    if sure?, do: assert(open(world, replica) -- unresolved == [])
    world
  end

  defp opened(nil, op) do
    op
    |> Map.take([:replica, :subject, :units, :content, :jti])
    |> Map.merge(%{status: :open, soft: false, restarted: false})
  end

  defp opened(%{soft: true, restarted: true, status: :uncertain} = key, _), do: %{key | status: :open}
  defp opened(key, _), do: key

  defp open(world, replica),
    do: for({k, %{replica: ^replica, status: :open}} <- world.keys, do: id(k))

  defp admissions(world, op, key) do
    cond do
      op.draining -> [:draining]
      op.joined -> [:ok | @unsure]
      key == nil or key.replica != op.replica -> op.fresh
      key.status == :open and op.settling -> [:conflict]
      key.status == :open and key.content == op.content -> [:ok]
      key.status == :open -> [:conflict]
      forgotten?(world, key) -> [:conflict | op.fresh]
      volatile?(key) and key.content == op.content -> [:ok, :conflict]
      true -> [:conflict]
    end
  end

  defp settlements(world, op, key) do
    receipt = key && {:ok, receipt(id(op.k), op.units, key.units)}

    cond do
      key == nil -> [{:error, :not_found}]
      key.status == :open -> [receipt]
      forgotten?(world, key) and volatile?(key) -> [receipt, {:error, :conflict}, {:error, :not_found}]
      forgotten?(world, key) and key.status == op.units -> [receipt, {:error, :not_found}]
      forgotten?(world, key) -> [{:error, :conflict}, {:error, :not_found}]
      key.status == op.units -> [receipt]
      volatile?(key) -> [receipt, {:error, :conflict}]
      true -> [{:error, :conflict}]
    end
  end

  # A compacted journal drops settled attempts. Only the ledger knows them then.
  defp forgotten?(world, key),
    do: key.status != :open and key.restarted and world.compact < 256

  # An uncertain outcome stays open in the journal until the ledger answers. After
  # a restart a measured cost can still replace it, within the same hold.
  defp volatile?(key), do: key.status == :uncertain and key.soft and key.restarted

  defp receipt(id, :uncertain, estimate),
    do: %{attempt_id: id, status: :uncertain, charged_units: estimate, overage_units: 0}

  defp receipt(id, units, estimate) do
    %{
      attempt_id: id,
      status: :settled,
      charged_units: min(units, estimate),
      overage_units: max(units - estimate, 0)
    }
  end

  # What the ledger owes to each answer, at each moment and in each outage.
  defp check(world) do
    view = Books.view(world.books)

    for {path, account} <- view.accounts do
      assert account.spent <= account.used and account.used <= account.funded, "#{path} overspends"
    end

    charged =
      for {k, key} <- world.keys do
        own = view.reservations[view.attempts[id(k)]]
        assert own != nil and own.jti == key.jti, "call #{k} runs without a hold"
        spent = Enum.sum_by(overages(view, k), & &1.spent)

        if is_integer(key.status) do
          base = if own.unresolved, do: 0, else: min(key.status, key.units)
          assert own.spent == base, "call #{k} has a wrong charge"
          assert spent <= max(key.status - key.units, 0), "call #{k} pays its overage twice"
        else
          assert {own.unresolved, own.granted, spent} == {true, key.units, 0},
                 "call #{k} has no hold for its worst case"
        end

        own.spent + spent
      end

    assert Enum.sum(charged) == view.accounts["t"].spent, "a charge belongs to no call"
    world
  end

  defp overages(view, k) do
    hash = Mesh.Meter.Ledger.derived_id({:charge, id(k)})
    for {_, r} <- view.reservations, r.hash == hash, do: r
  end

  # Only public calls of the broker may close the books.
  defp finish(world) do
    world = Enum.reduce(@subjects, unstall(world), &heal/2)
    world = ask(world, {:fund, 1_000_000})
    stopped = for {replica, %{draining: true}} <- world.replicas, do: replica
    world = Enum.reduce(stopped, world, &step({:restart, &1, :shutdown}, &2))
    world = world |> converge() |> balance()

    # A drain keeps the open calls, and their late cost replaces the hold.
    world = Enum.reduce(@replicas, world, &step({:drain, &1}, &2))
    late = for {k, %{status: :open} = key} <- Enum.sort(world.keys), do: {k, key}

    world =
      for {k, key} <- late, reduce: world do
        world -> step({:settle, key.replica, k, {:pct, 60 + rem(k, 3) * 40}}, world)
      end

    world = Enum.reduce(@replicas, check(world), &step({:restart, &1, :shutdown}, &2))
    world = world |> converge() |> balance()

    # Each caller repeats itself, and then changes its mind.
    world =
      for {k, key} <- Enum.sort(world.keys), other <- [0, 1], reduce: world do
        world when is_integer(key.status) ->
          step({:settle, key.replica, k, {:units, key.status + other}}, world)

        world ->
          world
      end

    world |> converge() |> balance()
  end

  defp heal(subject, world) do
    world = ask(world, {:down, subject, false})
    world = ask(world, {:script, subject, :reserve, []})
    ask(world, {:script, subject, :settle, []})
  end

  # An overage whose reservation ended needs one recovery to notice it and one to
  # charge it.
  defp converge(world) do
    world =
      for _ <- 1..3, replica <- @replicas, reduce: world do
        world -> step({:recover, replica}, world)
      end

    Enum.reduce(@replicas, world, &step({:flush, &1}, &2))
  end

  defp balance(world) do
    # The ledger itself ends the leases that a dead process left behind.
    world = ask(check(world), {:lapse, world.lost})
    view = Books.view(world.books)

    for {id, r} <- view.reservations do
      assert r.final, "reservation #{id} of claim #{r.jti} is stuck: #{inspect(r)}"
    end

    # A registration without an answer and without its process keeps its hold.
    orphans = for {_, r} <- view.reservations, r.jti in world.lost, do: r

    for {path, account} <- view.accounts do
      keys = for {_, key} <- world.keys, path in ["t", "t/#{key.subject}"], do: key
      spent = Enum.sum(for %{status: units} <- keys, is_integer(units), do: units)
      held = Enum.sum(for %{status: status} = key <- keys, is_atom(status), do: key.units)
      orphaned = Enum.sum(for r <- orphans, path in r.paths, do: Books.used(r))
      assert account.spent == spent, "#{path} charged #{account.spent}, and the calls cost #{spent}"
      assert account.used == spent + held + orphaned, "#{path} leaks a hold"
    end

    for {replica, %{outbox: outbox}} <- world.replicas do
      assert Outbox.charges(server: outbox) == [], "#{replica} has an open overage"

      kept =
        for {k, %{status: status}} <- world.keys, status in [:open, :uncertain], do: id(k)

      for attempt <- Outbox.pending_attempts(server: outbox) do
        assert attempt.status == :in_flight and attempt.attempt_id in kept,
               "#{replica} has a stuck attempt: #{inspect(attempt)}"
      end
    end

    world
  end

  ## Requests

  defp spec(world, key, subject, units, trace) do
    claims = %{
      jti: Mesh.Meter.Ledger.random_id(),
      tenant_id: "t",
      subjects: [%{kind: "tenant", id: "t"}, %{kind: "customer", id: subject}],
      session_id: "session",
      actor_uid: "actor",
      activation_id: "activation",
      request_id: key,
      trace_id: "trace-#{trace}",
      limits: [%{unit_kind: @cash, max_units: units}],
      exp: System.system_time(:second) + 3_600
    }

    {:ok, token} = ChargeToken.mint(claims, keys_server: world.keys_server)

    %{
      claims: claims,
      charge_token: token,
      idempotency_key: key,
      unit_kind: @cash,
      estimated_units: units,
      cost_basis: %{model: "mock"},
      ttl_seconds: 3_600
    }
  end

  defp send_admit(world, broker, key, subject, units) do
    spec = spec(world, key, subject, units, 1)
    :gen_server.send_request(broker, {:admit_attempt, spec})
  end

  defp admit!(world, broker, key, subject, units) do
    spec = spec(world, key, subject, units, 1)
    assert {:ok, %{attempt_id: id}} = Broker.admit_attempt(spec, broker: broker)
    id
  end
end
