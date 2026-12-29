defmodule Mesh.Meter.Broker do
  @moduledoc """
  One stable holder of prepaid ledger reservations. The broker verifies each
  call, removes duplicates and sends the ledger work to one worker per bucket
  key. It never waits for the ledger itself, so a slow call of one subject
  cannot hold up another. Only trusted broker code may supply verified claims.

  The meter records the attempt and its maximum cost before each dispatch.
  The broker forwards :bucket_pct (1..25) to the ledger when configured.

  Two interfaces share this path:

    * execute_call/3 runs the upstream operation in the calling process. An
      attempt whose caller dies stays held. Provider callbacks receive the
      validated spec and must enforce its token limits. Legacy zero-argument
      callbacks without a configured or explicit limit have an 8,192-token
      ceiling.
    * admit_attempt/2 and settle_attempt/3 serve another service, which makes
      the provider call itself. No process has to live between the two. Each
      attempt has its own claim, and the end of its token bounds its lease.
  """
  use GenServer
  require Logger
  alias Mesh.Metrics
  alias Mesh.Meter.{Bucket, Channel, ChargeToken, Ledger, Outbox, Recovery}

  @legacy_token_ceiling 8_192
  @sweep_ms 5_000
  # Ledger calls of one sweep at a time.
  @parallel 16
  @charge_max_ms 3_600_000
  @stop_ms 4_000
  @cash "provider_cash_exposure"

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  def execute_call(spec, upstream_fun, opts \\ []) do
    case GenServer.call(server(opts), {:admit, spec, is_function(upstream_fun, 0)}, :infinity) do
      {:dispatch, broker, attempt, spec} ->
        result = run_upstream(upstream_fun, spec)
        GenServer.call(broker, {:complete, attempt, result}, :infinity)

      reply ->
        reply
    end
  end

  @doc """
  Reserves and authorizes one attempt of another service. The spec has a
  :charge_token, :idempotency_key, :unit_kind, :estimated_units, :cost_basis and
  :ttl_seconds. A cost basis without token counts is valid for cash exposure
  only, because the estimate is then the ceiling. An optional :scope separates
  the attempts of one kind of caller, see attempt_id/3.

  A repeated request returns the first admission. A request with other content
  under the same key is a conflict.
  """
  @spec admit_attempt(map(), keyword()) :: {:ok, map()} | {:error, atom()}
  def admit_attempt(spec, opts \\ []),
    do: GenServer.call(server(opts), {:admit_attempt, spec}, :infinity)

  @doc """
  Settles an attempt of admit_attempt/2 for the tenant in opts[:tenant_id].

  The outcome has :actual_units, :uncertain and :tokens. Without a cost, an
  uncertain call keeps its estimate, and any other call was never dispatched
  and costs nothing. A cost above the estimate becomes a second charge, which
  the journal keeps until the ledger takes it.

  The journal has the outcome before this function returns :ok, also when the
  ledger is down. A repeated outcome returns the first receipt.
  """
  @spec settle_attempt(String.t(), map(), keyword()) :: {:ok, map()} | {:error, atom()}
  def settle_attempt(attempt_id, outcome, opts \\ []) do
    with {:ok, outcome} <- outcome(outcome) do
      tenant = Keyword.fetch!(opts, :tenant_id)
      GenServer.call(server(opts), {:settle_attempt, attempt_id, tenant, outcome}, :infinity)
    end
  end

  @doc """
  The attempt ID that a tenant gets for one idempotency key, on each node.

  A scope has its own IDs, which start with the name of the scope. So one scope
  can neither find nor settle the attempts of another, on any node and after a
  restart. Attempts without a scope have IDs without a dot.
  """
  def attempt_id(tenant_id, idempotency_key, scope \\ nil)

  def attempt_id(tenant_id, key, nil), do: Ledger.derived_id({:attempt, tenant_id, key})

  def attempt_id(tenant_id, key, scope),
    do: scope_prefix(scope) <> Ledger.derived_id({:attempt, tenant_id, scope, key})

  @doc "Whether attempt_id/3 can give this ID in the scope."
  def in_scope?(attempt_id, nil), do: not String.contains?(attempt_id, ".")
  def in_scope?(attempt_id, scope), do: String.starts_with?(attempt_id, scope_prefix(scope))

  defp scope_prefix(scope), do: Ledger.derived_id({:attempt_scope, scope}) <> "."

  def drain(server \\ __MODULE__), do: GenServer.call(server, :drain, :infinity)
  def flush_all(server \\ __MODULE__), do: GenServer.call(server, :flush, :infinity)
  def recover_outbox(server \\ __MODULE__), do: GenServer.call(server, :recover, :infinity)

  defp server(opts), do: opts[:broker] || opts[:meter_broker] || opts[:server] || __MODULE__

  defp outcome(outcome) do
    units = outcome[:actual_units]
    uncertain = outcome[:uncertain] || false
    tokens = outcome[:tokens] || %{}

    cond do
      not is_boolean(uncertain) or not is_map(tokens) -> {:error, :invalid_usage}
      uncertain and not is_nil(units) -> {:error, :invalid_usage}
      uncertain -> {:ok, %{units: :uncertain, tokens: tokens}}
      is_nil(units) -> {:ok, %{units: 0, tokens: tokens}}
      is_integer(units) and units >= 0 -> {:ok, %{units: units, tokens: tokens}}
      true -> {:error, :invalid_usage}
    end
  end

  @impl true
  def init(opts) do
    Process.flag(:trap_exit, true)
    adapter = opts[:adapter] || Mesh.Meter.GRPC
    holder = Keyword.fetch!(opts, :holder_id)

    rpc =
      opts
      |> Keyword.take([
        :endpoint,
        :channel,
        :auth_token,
        :auth_token_file,
        :tls_ca_file,
        :tls_cert_file,
        :tls_key_file,
        :allow_insecure_local
      ])
      |> Keyword.merge(opts[:adapter_opts] || [])
      |> Keyword.put(:holder_id, holder)

    # The settings that each worker and recovery gets.
    config = %{
      holder: holder,
      adapter: adapter,
      metrics: Keyword.take(opts, [:metrics_table]),
      outbox: [server: opts[:outbox] || Outbox],
      token_opts: Keyword.take(opts, [:keys_server, :invalidated_jtis]),
      duration: opts[:max_call_duration_ms] || 5_000,
      ttl: opts[:ttl_seconds] || 30,
      bucket_pct: opts[:bucket_pct],
      target: opts[:bucket_target_units] || 1_000,
      step: opts[:watermark_step_units] || 1,
      fallback: opts[:outage_fallback_units] || 0,
      # Reservation ID and the process that alone may settle it.
      live: :ets.new(:mesh_meter_live, [:set, :public])
    }

    state = %{
      config: config,
      rpc: rpc,
      ceiling: opts[:max_token_ceiling],
      channel: nil,
      draining: false,
      # Results of execute_call/3 by credential and idempotency key.
      cache: %{},
      # Attempts of admit_attempt/2 by attempt ID.
      attempts: %{},
      # Bucket key => %{pid, jobs}, and the reverse.
      workers: %{},
      pids: %{},
      # Job reference => {bucket key, what to do with the result}.
      jobs: %{},
      # Jobs for many workers, a few at a time.
      batches: %{},
      # The one recovery that runs, and the callers that wait for the next one.
      recovery: nil,
      waiting: [],
      # Charge ID => %{due, delay} for the overage that the ledger has not taken.
      charges: %{}
    }

    if ChargeToken.opaque_id?(holder) and
         (is_nil(config.bucket_pct) or config.bucket_pct in 1..25) and
         (is_nil(state.ceiling) or (is_integer(state.ceiling) and state.ceiling > 0)) and
         Enum.all?([config.target, config.step, config.ttl], &(is_integer(&1) and &1 > 0)) and
         Enum.all?([config.duration, config.fallback], &(is_integer(&1) and &1 >= 0)) do
      Process.send_after(self(), :sweep, @sweep_ms)

      if adapter == Mesh.Meter.GRPC and is_nil(rpc[:channel]),
        do: {:ok, connect(state)},
        else: {:ok, state}
    else
      {:stop, :invalid_broker_options}
    end
  end

  defp connect(state) do
    {:ok, pid} = Channel.start_link(self(), state.rpc)
    %{state | channel: pid}
  end

  @impl true
  def handle_info({:done, pid, ref, result, live?}, state) do
    case Map.pop(state.jobs, ref) do
      {nil, _} ->
        {:noreply, state}

      {{key, tag}, jobs} ->
        state = %{state | jobs: jobs} |> job_done(key, pid, live?)
        {:noreply, result(tag, result, state)}
    end
  end

  def handle_info({:recovered, pid, totals, charges}, %{recovery: %{pid: pid}} = state),
    do: {:noreply, recovered(state, totals, charges)}

  def handle_info({:channel, pid, nil}, %{channel: pid} = state),
    do: {:noreply, %{state | rpc: Keyword.delete(state.rpc, :channel)}}

  def handle_info({:channel, pid, channel}, %{channel: pid} = state),
    do: {:noreply, %{state | rpc: Keyword.put(state.rpc, :channel, channel)}}

  def handle_info(:sweep, state) do
    Process.send_after(self(), :sweep, @sweep_ms)
    now = System.system_time(:second)
    cache = Map.reject(state.cache, fn {_, v} -> Map.has_key?(v, :result) and v.exp <= now end)

    attempts =
      Map.reject(state.attempts, fn {_, a} ->
        a.status in [:open, :done] and a.exp + Recovery.grace_s() < now
      end)

    state = %{state | cache: cache, attempts: attempts}
    {:noreply, if(state.recovery, do: state, else: recover(state, [], :due))}
  end

  def handle_info({:DOWN, ref, :process, _, _}, state) do
    # A caller may die after dispatch. Keep its amount held and release any
    # concurrent retries without starting another upstream operation.
    case Enum.find(state.cache, fn {_, entry} -> entry[:monitor] == ref end) do
      nil -> {:noreply, state}
      {key, _} -> {:noreply, complete_cache(state, key, {:error, :upstream_failed})}
    end
  end

  def handle_info({:EXIT, pid, _}, %{channel: pid} = state),
    do: {:noreply, connect(%{state | rpc: Keyword.delete(state.rpc, :channel)})}

  def handle_info({:EXIT, pid, reason}, %{recovery: %{pid: pid}} = state) do
    Logger.error("meter recovery ended: #{inspect(reason)}")
    :ets.match_delete(state.config.live, {:_, pid})
    {:noreply, recovered(state, Recovery.zero(), [])}
  end

  def handle_info({:EXIT, pid, reason}, %{pids: pids} = state) when is_map_key(pids, pid) do
    # The journal still has the attempts of this worker. Recovery closes them.
    Logger.error("meter worker ended: #{inspect(reason)}")
    :ets.match_delete(state.config.live, {:_, pid})
    {key, pids} = Map.pop(pids, pid)
    {lost, jobs} = Map.split_with(state.jobs, fn {_, {owner, _}} -> owner == key end)
    state = %{state | pids: pids, jobs: jobs, workers: Map.delete(state.workers, key)}

    state =
      Enum.reduce(lost, state, fn {_, {_, tag}}, state ->
        result(tag, {:error, :ledger_unavailable}, state)
      end)

    {:noreply, state}
  end

  def handle_info(_, state), do: {:noreply, state}

  @impl true
  def terminate(reason, state) do
    deadline = System.monotonic_time(:millisecond) + @stop_ms

    if reason in [:normal, :shutdown] and not state.draining do
      refs =
        for {_, %{pid: pid}} <- state.workers, into: MapSet.new() do
          ref = make_ref()
          Bucket.run(pid, ref, :close, state.rpc)
          ref
        end

      await_closed(refs, deadline)
    end

    # No process of the broker may outlive it, because the next one takes over
    # its journal.
    helpers = for %{pid: pid} when is_pid(pid) <- [state.recovery], do: pid
    stop_all(Map.keys(state.pids) ++ helpers, :kill, deadline)
    stop_all(List.wrap(state.channel), :shutdown, deadline)
  end

  defp await_closed(refs, deadline) do
    if MapSet.size(refs) > 0 do
      receive do
        {:done, _, ref, _, _} -> await_closed(MapSet.delete(refs, ref), deadline)
        {:EXIT, _, reason} when reason not in [:normal, :shutdown] -> :ok
      after
        remaining(deadline) -> :ok
      end
    end
  end

  defp stop_all(pids, reason, deadline) do
    monitors = for pid <- pids, do: {pid, Process.monitor(pid)}
    for pid <- pids, do: Process.exit(pid, reason)

    for {pid, ref} <- monitors do
      receive do
        {:DOWN, ^ref, :process, ^pid, _} -> :ok
      after
        remaining(deadline) + 500 -> :ok
      end
    end

    :ok
  end

  defp remaining(deadline), do: max(0, deadline - System.monotonic_time(:millisecond))

  @impl true
  def handle_call({:admit_attempt, _}, _, %{draining: true} = state),
    do: {:reply, {:error, :draining}, state}

  def handle_call({:admit, _, _}, _, %{draining: true} = state),
    do: {:reply, {:error, :draining}, state}

  def handle_call({:admit, spec, legacy}, from, state) do
    unit = spec[:unit_kind] || "customer_credits"

    with {:ok, claims} <- credentials(spec, state.config.token_opts),
         {:ok, cap} <- limit(claims, unit, spec[:estimated_units]),
         {:ok, spec} <- check_ceiling(spec, state.ceiling, legacy) do
      key = cache_key(spec)
      hash = spec[:request_hash]
      now = System.system_time(:second)

      case state.cache[key] do
        %{exp: exp} when exp <= now ->
          {:reply, {:error, :expired}, state}

        nil when not is_nil(key) and not is_binary(hash) ->
          {:reply, {:error, :invalid_request_hash}, state}

        nil ->
          entry = %{hash: hash, waiters: [], exp: claims.exp, monitor: nil}
          state = if key, do: put_in(state.cache[key], entry), else: state
          call = %{spec: spec, claims: claims, unit: unit, cap: cap, cache_key: key}
          bucket = {claims.subjects, unit, claims.jti}
          {:noreply, dispatch(state, bucket, {:admit, call}, {:admit, key, from, spec})}

        %{hash: ^hash, result: result} ->
          {:reply, result, state}

        %{hash: ^hash, waiters: waiters} ->
          {:noreply, put_in(state.cache[key].waiters, [from | waiters])}

        _ ->
          {:reply, {:error, :conflict}, state}
      end
    else
      {:error, reason} -> {:reply, {:error, reason}, state}
    end
  end

  def handle_call({:complete, attempt, result}, from, state) do
    bucket = {attempt.subjects, attempt.unit_kind, attempt.jti}
    job = {:complete, attempt, result}
    {:noreply, dispatch(state, bucket, job, {:complete, attempt.cache_key, from})}
  end

  def handle_call({:admit_attempt, spec}, from, state) do
    unit = spec[:unit_kind]

    with {:ok, claims} <- credentials(spec, state.config.token_opts),
         {:ok, cap} <- limit(claims, unit, spec[:estimated_units]),
         {:ok, spec} <- service_basis(spec, state.ceiling),
         :ok <- service_request(spec) do
      id = attempt_id(claims.tenant_id, spec.idempotency_key, spec[:scope])
      spec = Map.put(spec, :request_hash, request_hash(spec, claims))
      hash = spec.request_hash

      case state.attempts[id] do
        nil ->
          bucket = {claims.subjects, unit, claims.jti}

          entry = %{
            status: :admitting,
            tenant: claims.tenant_id,
            hash: hash,
            bucket: bucket,
            exp: claims.exp,
            admission: %{
              attempt_id: id,
              granted_units: spec.estimated_units,
              expires_at: claims.exp
            },
            admits: [from],
            settles: []
          }

          call = %{id: id, spec: spec, claims: claims, unit: unit, cap: cap}
          state = put_in(state.attempts[id], entry)
          {:noreply, dispatch(state, bucket, {:admit_attempt, call}, {:admit_attempt, id})}

        %{hash: ^hash, status: :admitting} ->
          {:noreply, update_in(state.attempts[id].admits, &[from | &1])}

        %{hash: ^hash, status: :open, admission: admission} ->
          {:reply, {:ok, admission}, state}

        _ ->
          {:reply, {:error, :conflict}, state}
      end
    else
      {:error, reason} -> {:reply, {:error, reason}, state}
    end
  end

  def handle_call({:settle_attempt, id, tenant, outcome}, from, state) do
    case state.attempts[id] do
      nil ->
        # Another broker process admitted it. Only the journal can know it.
        entry = %{
          status: :open,
          tenant: tenant,
          hash: nil,
          bucket: {:attempt, id},
          exp: System.system_time(:second),
          admission: nil,
          admits: [],
          settles: []
        }

        {:noreply, settle(put_in(state.attempts[id], entry), id, from, outcome)}

      %{tenant: ^tenant} ->
        {:noreply, settle(state, id, from, outcome)}

      _ ->
        {:reply, {:error, :not_found}, state}
    end
  end

  def handle_call(:drain, from, state) do
    jobs = for {key, _} <- state.workers, do: {key, :close}

    finish = fn totals, state ->
      unresolved =
        for %{status: :in_flight} = a <- Outbox.pending_attempts(state.config.outbox),
            do: a.attempt_id

      reply = %{settled_reservations: totals.closed, unresolved_attempts: unresolved}
      GenServer.reply(from, {:ok, reply})
      state
    end

    {:noreply, batch(%{state | draining: true}, jobs, %{closed: 0, left: 0}, finish)}
  end

  def handle_call(:flush, from, state) do
    jobs = for {key, _} <- state.workers, do: {key, :close}

    finish = fn totals, state ->
      reply = if totals.left == 0, do: :ok, else: {:error, :ledger_unavailable}
      GenServer.reply(from, reply)
      state
    end

    {:noreply, batch(state, jobs, %{closed: 0, left: 0}, finish)}
  end

  def handle_call(:recover, from, %{recovery: nil} = state),
    do: {:noreply, recover(state, [from], :all)}

  def handle_call(:recover, from, state),
    do: {:noreply, %{state | waiting: [from | state.waiting]}}

  # A recovery replays the journal first and then sweeps all workers.
  defp recover(state, callers, charges) do
    parent = self()
    ctx = Map.put(state.config, :rpc, state.rpc)

    pid =
      spawn_link(fn ->
        totals = Recovery.run(ctx, self())
        ids = for charge <- Outbox.charges(ctx.outbox), do: charge.charge_id
        send(parent, {:recovered, self(), totals, ids})
      end)

    %{state | recovery: %{pid: pid, callers: callers, charges: charges}}
  end

  defp recovered(%{recovery: %{callers: callers, charges: mode}} = state, totals, ids) do
    # Another process must not match this recovery any more.
    state = %{state | recovery: %{state.recovery | pid: nil}}
    now = System.monotonic_time(:millisecond)
    new = for id <- ids, not is_map_key(state.charges, id), into: %{}, do: {id, charge(now)}
    state = %{state | charges: Map.merge(state.charges, new)} |> gauge()

    due =
      for {id, %{due: due, running: false}} <- state.charges,
          not state.draining and (mode == :all or due <= now),
          do: {{:charge, id}, {:charge, id}}

    sweeps = for {key, _} <- state.workers, do: {key, :sweep}

    batch(state, sweeps ++ due, totals, fn totals, state ->
      for from <- callers, do: GenServer.reply(from, {:ok, totals})
      state = %{state | recovery: nil}

      case state.waiting do
        [] -> state
        waiting -> recover(%{state | waiting: []}, waiting, :all)
      end
    end)
  end

  defp charge(now), do: %{due: now, delay: @sweep_ms, running: false}

  defp gauge(state) do
    pending = map_size(state.charges)
    metrics = state.config.metrics
    Metrics.set_gauge(:session_mesh_meter_overage_pending, pending, %{}, metrics)
    state
  end

  # Runs jobs of many workers, and calls finish with the sum of their results.
  defp batch(state, jobs, totals, finish) do
    ref = make_ref()
    {now, later} = Enum.split(jobs, @parallel)

    if now == [] do
      finish.(totals, state)
    else
      entry = %{todo: later, running: length(now), totals: totals, finish: finish}
      state = put_in(state.batches[ref], entry)
      Enum.reduce(now, state, &batch_job(&2, ref, &1))
    end
  end

  defp batch_job(state, ref, {key, {:charge, id} = job}) do
    new = charge(System.monotonic_time(:millisecond))
    entry = Map.put(state.charges[id] || new, :running, true)
    state = put_in(state.charges[id], entry)
    dispatch(state, key, job, {:charge, id, {:batch, ref}})
  end

  defp batch_job(state, ref, {key, job}), do: dispatch(state, key, job, {:batch, ref})

  defp dispatch(state, key, job, tag) do
    {pid, state} = worker(state, key)
    ref = make_ref()
    Bucket.run(pid, ref, job, state.rpc)
    state = update_in(state.workers[key].jobs, &(&1 + 1))
    put_in(state.jobs[ref], {key, tag})
  end

  defp worker(state, key) do
    case state.workers[key] do
      %{pid: pid} ->
        {pid, state}

      nil ->
        {:ok, pid} = Bucket.start_link(state.config)
        workers = Map.put(state.workers, key, %{pid: pid, jobs: 0})
        {pid, %{state | workers: workers, pids: Map.put(state.pids, pid, key)}}
    end
  end

  defp job_done(state, key, pid, live?) do
    case state.workers[key] do
      %{jobs: 1} when not live? ->
        GenServer.cast(pid, :stop)
        %{state | workers: Map.delete(state.workers, key), pids: Map.delete(state.pids, pid)}

      _ ->
        update_in(state.workers[key].jobs, &(&1 - 1))
    end
  end

  # What each finished job means for its callers.
  defp result({:admit, key, {caller, _} = from, spec}, {:ok, attempt}, state) do
    GenServer.reply(from, {:dispatch, self(), attempt, spec})
    if key, do: put_in(state.cache[key].monitor, Process.monitor(caller)), else: state
  end

  defp result({:admit, key, from, _}, error, state) do
    GenServer.reply(from, error)

    if key do
      {entry, cache} = Map.pop(state.cache, key)
      Enum.each(entry.waiters, &GenServer.reply(&1, error))
      %{state | cache: cache}
    else
      state
    end
  end

  defp result({:complete, key, from}, reply, state) do
    state = complete_cache(state, key, reply)
    GenServer.reply(from, reply)
    state
  end

  defp result({:admit_attempt, id}, :ok, state) do
    entry = state.attempts[id]
    Enum.each(entry.admits, &GenServer.reply(&1, {:ok, entry.admission}))
    # A caller that gave up can settle before its admission is complete.
    state = put_in(state.attempts[id], %{entry | status: :open, admits: [], settles: []})
    resume(state, id, entry.settles)
  end

  defp result({:admit_attempt, id}, error, state) do
    {entry, attempts} = Map.pop(state.attempts, id)
    Enum.each(entry.admits, &GenServer.reply(&1, error))
    for {from, _} <- entry.settles, do: GenServer.reply(from, {:error, :not_found})
    %{state | attempts: attempts}
  end

  defp result({:settle, id, from, outcome}, {:settled, receipt, charge}, state) do
    entry = state.attempts[id]
    done = Map.merge(entry, %{status: :done, units: outcome.units, receipt: receipt, settles: []})
    state = state |> put_in([:attempts, id], done) |> resume(id, entry.settles)

    if charge do
      now = System.monotonic_time(:millisecond)
      state = put_in(state.charges[charge], %{charge(now) | running: true}) |> gauge()
      # The first try runs before the reply. A ledger that ignores `incurred`
      # can give this charge the slot that the next call of the caller needs.
      if state.draining do
        GenServer.reply(from, {:ok, receipt})
        put_in(state.charges[charge].running, false)
      else
        tag = {:charge, charge, {:receipt, from, receipt}}
        dispatch(state, {:charge, charge}, {:charge, charge}, tag)
      end
    else
      GenServer.reply(from, {:ok, receipt})
      state
    end
  end

  defp result({:settle, id, from, _}, error, state) do
    GenServer.reply(from, error)
    entry = state.attempts[id]
    for {from, _} <- entry.settles, do: GenServer.reply(from, error)

    if entry.admission,
      do: put_in(state.attempts[id], %{entry | status: :open, settles: []}),
      else: %{state | attempts: Map.delete(state.attempts, id)}
  end

  defp result({:charge, id, next}, result, state) do
    state =
      if result == :ok do
        %{state | charges: Map.delete(state.charges, id)}
      else
        now = System.monotonic_time(:millisecond)
        %{delay: delay} = state.charges[id] || charge(now)
        next_delay = min(delay * 2, @charge_max_ms)
        entry = %{due: now + delay, delay: next_delay, running: false}
        put_in(state.charges[id], entry)
      end

    state = gauge(state)

    case next do
      {:batch, _} = tag ->
        result(tag, Recovery.zero(), state)

      {:receipt, from, receipt} ->
        GenServer.reply(from, {:ok, receipt})
        state
    end
  end

  defp result({:batch, ref}, result, state) do
    batch = state.batches[ref]
    totals = sum(batch.totals, result)

    case batch do
      %{todo: [job | todo]} ->
        batch = %{batch | todo: todo, totals: totals}
        batch_job(put_in(state.batches[ref], batch), ref, job)

      %{running: 1, finish: finish} ->
        finish.(totals, %{state | batches: Map.delete(state.batches, ref)})

      %{running: n} ->
        put_in(state.batches[ref], %{batch | running: n - 1, totals: totals})
    end
  end

  # A worker that died leaves its reservations to the journal.
  defp sum(totals, {:error, _}), do: totals
  defp sum(totals, result), do: Map.merge(totals, result, fn _, a, b -> a + b end)

  defp settle(state, id, from, %{units: units} = outcome) do
    case state.attempts[id] do
      %{status: :open, bucket: bucket, tenant: tenant} ->
        state = put_in(state.attempts[id].status, :settling)
        job = {:settle, id, tenant, outcome}
        dispatch(state, bucket, job, {:settle, id, from, outcome})

      %{status: :done, units: ^units, receipt: receipt} ->
        GenServer.reply(from, {:ok, receipt})
        state

      %{status: :done} ->
        GenServer.reply(from, {:error, :conflict})
        state

      _ ->
        update_in(state.attempts[id].settles, &[{from, outcome} | &1])
    end
  end

  defp resume(state, id, settles) do
    settles
    |> Enum.reverse()
    |> Enum.reduce(state, fn {from, outcome}, state -> settle(state, id, from, outcome) end)
  end

  defp cache_key(%{idempotency_key: key} = spec) when not is_nil(key) do
    # Scope the response to the same credential, even on a cache hit.
    scope = {spec[:charge_token] || spec[:claims], spec[:unit_kind] || "customer_credits", key}
    :crypto.hash(:sha256, :erlang.term_to_binary(scope))
  end

  defp cache_key(_), do: nil

  defp complete_cache(state, nil, _), do: state

  defp complete_cache(state, key, result) do
    case state.cache[key] do
      %{waiters: waiters, monitor: monitor} = entry ->
        Process.demonitor(monitor, [:flush])
        Enum.each(waiters, &GenServer.reply(&1, result))
        put_in(state.cache[key], %{hash: entry.hash, result: result, exp: entry.exp})

      # The caller died while its worker still settled the measured result.
      %{result: _} ->
        put_in(state.cache[key].result, result)

      nil ->
        state
    end
  end

  defp credentials(%{charge_token: token}, opts), do: ChargeToken.verify(token, opts)
  defp credentials(spec, opts), do: ChargeToken.validate(spec[:claims], opts)

  defp limit(claims, unit, units) do
    case Enum.find(claims.limits, &(&1.unit_kind == unit)) do
      %{max_units: cap} when is_integer(units) and units > 0 and units <= cap -> {:ok, cap}
      _ -> {:error, :insufficient_funds}
    end
  end

  defp check_ceiling(
         %{cost_basis: %{model: model, input_tokens_est: input, max_output_tokens: output}} = spec,
         configured,
         legacy
       )
       when is_binary(model) and model != "" and is_integer(input) and input >= 0 and
              is_integer(output) and output >= 0 do
    # Only the legacy zero-argument interface can omit an explicit ceiling.
    default = configured || if(legacy, do: @legacy_token_ceiling)
    ceiling = Map.get(spec, :max_token_ceiling, default)

    if is_integer(ceiling) and ceiling in 1..0xFFFFFFFFFFFFFFFF and
         input + output <= ceiling and (is_nil(configured) or ceiling <= configured),
       do: {:ok, Map.put(spec, :max_token_ceiling, ceiling)},
       else: {:error, :token_ceiling_exceeded}
  end

  defp check_ceiling(_, _, _), do: {:error, :invalid_cost_basis}

  # A service that prices its calls itself has a ceiling in cash. It can leave
  # out the token counts, but only one of them has no meaning.
  defp service_basis(%{cost_basis: %{model: model} = basis} = spec, configured)
       when is_binary(model) and model != "" do
    counts = Map.take(basis, [:input_tokens_est, :max_output_tokens])

    cond do
      counts == %{} and spec.unit_kind == @cash -> {:ok, spec}
      map_size(counts) == 2 and is_nil(configured) -> with_counts(spec, counts)
      true -> check_ceiling(spec, configured, false)
    end
  end

  defp service_basis(_, _), do: {:error, :invalid_cost_basis}

  defp with_counts(spec, counts) do
    if Enum.all?(Map.values(counts), &(is_integer(&1) and &1 in 0..0xFFFFFFFFFFFFFFFF)),
      do: {:ok, spec},
      else: {:error, :invalid_cost_basis}
  end

  defp service_request(spec) do
    cond do
      not ChargeToken.opaque_id?(spec[:idempotency_key]) -> {:error, :invalid_request}
      not is_binary(spec[:charge_token]) -> {:error, :invalid_token}
      not (is_integer(spec[:ttl_seconds]) and spec.ttl_seconds > 0) -> {:error, :invalid_ttl}
      true -> :ok
    end
  end

  # A retry has a new token, so its ID and its end are no part of the request.
  defp request_hash(spec, claims) do
    request = {
      Map.take(spec, [:unit_kind, :estimated_units, :cost_basis, :ttl_seconds]),
      Map.drop(claims, [:jti, :exp])
    }

    :crypto.hash(:sha256, :erlang.term_to_binary(request, [:deterministic]))
  end

  defp run_upstream(fun, spec) do
    result = if is_function(fun, 1), do: fun.(spec), else: fun.()

    case result do
      {:error, _} = error -> error
      {:ok, response, units, usage} -> {:ok, response, units, usage}
      {:ok, response, units} when is_integer(units) -> {:ok, response, units, %{}}
      {:ok, response, usage} when is_map(usage) -> measured(spec, response, usage)
      {:ok, response} -> measured(spec, response, response)
      response -> measured(spec, response, response)
    end
  rescue
    _ -> {:error, :upstream_failed}
  catch
    _, _ -> {:error, :upstream_failed}
  end

  defp measured(spec, response, details) do
    usage = if is_map(details), do: details, else: %{}

    units =
      if fun = spec[:actual_units_fn],
        do: fun.(response),
        else: Map.get(usage, :actual_units, spec.estimated_units)

    {:ok, response, units, usage}
  end
end
