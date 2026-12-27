defmodule Mesh.Ingress.WakeGate do
  @moduledoc """
  Bounds parked requests before starting any wake. Only the runtime wake
  callback runs in the worker. The gateway retains the original request.
  """
  use GenServer
  alias Mesh.Ingress.{Browser, Headers, Login}
  alias Mesh.RouteSync

  @robots {"x-robots-tag", "noindex"}
  @html [{"content-type", "text/html; charset=utf-8"}, @robots]
  @retry {"retry-after", "2"}
  @click ~s(<form method="post" action="/.mesh/wake/confirm"><button>Click to wake</button></form>)
  @splash ~s(<p>Waking sandbox…</p>)

  def start_link(opts \\ []),
    do: GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))

  defp server(opts), do: opts[:wake_gate] || opts[:server] || __MODULE__

  @spec classify(String.t(), Headers.t()) :: :browser_nav | :websocket | :grpc | :api
  def classify(method, headers) do
    cond do
      Browser.websocket_upgrade?(method, headers) ->
        :websocket

      media?(headers, "content-type", ~r/\Aapplication\/grpc(?:\+[\w.-]+)?\z/i) ->
        :grpc

      method == "GET" and Headers.values(headers, "upgrade") == [] and
          media?(headers, "accept", ~r/\Atext\/html\z/i) ->
        :browser_nav

      true ->
        :api
    end
  end

  defp media?(headers, name, pattern) do
    Enum.any?(Headers.values(headers, name), fn value ->
      Enum.any?(String.split(value, ","), fn item ->
        media = item |> String.split(";", parts: 2) |> hd() |> String.trim()
        Regex.match?(pattern, media)
      end)
    end)
  end

  @doc "Carry this marker on the request or options once upstream has accepted it."
  def mark_handed_off(request) when is_map(request), do: Map.put(request, :handed_off, true)
  def mark_handed_off(opts) when is_list(opts), do: Keyword.put(opts, :handed_off, true)

  @doc false
  def check_handoff(method, handed_off) do
    if handed_off && Browser.unsafe_method?(method),
      do: {:respond, 503, [@robots], "already handed off"},
      else: :ok
  end

  @spec handle_parked(String.t(), Headers.t(), map(), Mesh.Principal.t(), (-> any()), keyword()) ::
          {:ok, term()} | {:respond, integer(), Headers.t(), binary()}
  def handle_parked(method, headers, route, principal, wake_fn, opts \\ []) do
    with :ok <- check_handoff(method, opts[:handed_off]) do
      if Browser.wake_click_required?(headers) and
           not Login.wake_click_confirmed?(RouteSync.binding_id(route), principal.actor_id, opts) do
        {:respond, 200, @html, @click}
      else
        actor = {principal.tenant_id, principal.actor_id}
        target = {route.tenant_id, route.owner_actor_uid, route.activation_id}
        grant = {route.route_id, route[:route_epoch]}
        bytes = parked_bytes(headers, opts)
        kind = classify(method, headers)

        GenServer.call(
          server(opts),
          {:park, actor, target, grant, bytes, kind, wake_fn, opts[timeout_key(kind)]},
          :infinity
        )
      end
    end
  end

  @doc """
  The limit that applies to a wake of this kind. A browser polls a splash page,
  so its wake can wait for a new worker. Any other request blocks in Envoy, and
  its wake must end before the ext_authz timeout.
  """
  def timeout_key(:browser_nav), do: :cold_wake_timeout_ms
  def timeout_key(_), do: :wake_timeout_ms

  defp parked_bytes(headers, opts) do
    actual = opts[:body_bytes] || opts[:parked_bytes] || 0

    case Headers.values(headers, "content-length") do
      [] ->
        actual

      [length] ->
        case Integer.parse(length) do
          {n, ""} when n >= 0 -> max(n, actual)
          _ -> :invalid
        end

      _ ->
        :invalid
    end
  end

  defp timeout(:browser_nav), do: {:respond, 503, @html, "<p>Wake timeout</p>"}
  defp timeout(:api), do: {:respond, 503, [@retry, @robots], "wake timeout"}
  defp timeout(:websocket), do: {:respond, 503, [@robots], "wake timeout"}

  defp timeout(:grpc) do
    {:respond, 200,
     [
       {"content-type", "application/grpc"},
       {"grpc-status", "14"},
       {"grpc-message", "wake timeout"},
       @retry
     ], ""}
  end

  defp splash, do: {:respond, 202, [{"refresh", "2"} | @html], @splash}

  @doc false
  def admit?(key, opts) do
    GenServer.call(server(opts), {:admit, key, opts[:rate_limit], opts[:rate_window_ms]})
  end

  @doc "Take one wake from the `wake_per_sec` quota. Without rate leases, every wake passes."
  @spec admit_wake?(keyword()) :: boolean()
  def admit_wake?(opts), do: GenServer.call(server(opts), :admit_wake)

  @impl true
  def init(opts) do
    Process.flag(:trap_exit, true)
    limits = if opts[:config], do: opts[:config].limits, else: %{}

    lease =
      if opts[:config] && opts[:config].extensions.rate_lease.enabled,
        do: opts[:rate_lease] || Mesh.RateLease

    caps = %{
      actor:
        {opts[:max_parked_per_principal] || 8, opts[:max_parked_bytes_per_principal] || 1_048_576},
      route: {opts[:max_parked_per_route] || 64, opts[:max_parked_bytes_per_route] || 8_388_608}
    }

    Process.send_after(self(), :sweep, 30_000)

    {:ok,
     %{
       jobs: %{},
       refs: %{},
       lease: lease,
       usage: %{},
       nav: %{},
       caps: caps,
       timeouts: %{
         wake_timeout_ms: opts[:wake_timeout_ms] || limits[:wake_timeout_ms] || 15_000,
         cold_wake_timeout_ms:
           opts[:cold_wake_timeout_ms] || limits[:cold_wake_timeout_ms] || 90_000
       },
       max_jobs: opts[:wake_bulkhead_max] || limits[:wake_bulkhead_max] || 64,
       buckets: :ets.new(:buckets, [:private]),
       rate: opts[:rate_limit] || 1000,
       window: opts[:rate_window_ms] || 1000
     }}
  end

  defp now, do: System.monotonic_time(:millisecond)

  @impl true
  def handle_call({:admit, key, rate, window}, _, state) do
    rate = rate || state.rate
    window = window || state.window
    now = now()
    # Integer credits avoid losing fractional refills between adjacent requests.
    capacity = rate * window

    credits =
      case :ets.lookup(state.buckets, key) do
        [] -> capacity
        [{_, last, left, _}] -> min(capacity, left + (now - last) * rate)
      end

    :ets.insert(
      state.buckets,
      {key, now, if(credits >= window, do: credits - window, else: credits), now + window}
    )

    {:reply, credits >= window and consume(state, :req_per_sec), state}
  end

  def handle_call(:admit_wake, _, state), do: {:reply, consume(state, :wake_per_sec), state}

  def handle_call({:park, actor, target, {id, _} = grant, bytes, kind, wake, timeout}, from, state) do
    keys = [actor: actor, route: id]
    nav = {actor, target, grant}
    pending = if kind == :browser_nav, do: state.nav[nav]
    now = now()
    job = state.jobs[target]

    cond do
      pending == :pending ->
        {:reply, splash(), state}

      match?({_, expires} when expires > now, pending) ->
        {result, _} = pending
        {:reply, result, %{state | nav: Map.delete(state.nav, nav)}}

      not within_caps?(state, keys, bytes) or (is_nil(job) and not start_wake?(state)) ->
        {:reply, {:respond, 429, [@robots], "overloaded"}, state}

      true ->
        timeout = timeout || state.timeouts[timeout_key(kind)]
        cold = kind == :browser_nav
        state = if job, do: state, else: start_job(state, target, wake, cold, timeout)

        waiter = %{
          id: make_ref(),
          from: from,
          kind: kind,
          keys: keys,
          bytes: bytes,
          nav: nav,
          wake: wake,
          timeout: timeout
        }

        # A blocked request must not wait as long as the cold wake it joins.
        if state.jobs[target].cold and not cold,
          do: Process.send_after(self(), {:waiter_timeout, target, waiter.id}, timeout)

        state = update_usage(state, waiter, 1)
        state = update_in(state.jobs[target].waiters, &[waiter | &1])

        if kind == :browser_nav do
          {:reply, splash(), put_in(state.nav[nav], :pending)}
        else
          {:noreply, state}
        end
    end
  end

  defp start_wake?(state),
    do: map_size(state.jobs) < state.max_jobs and consume(state, :wake_per_sec)

  defp consume(%{lease: nil}, _), do: true

  defp consume(state, quota) do
    opts = [rate_lease: state.lease]

    case Mesh.RateLease.consume(quota, node(), 1, opts) do
      :ok -> true
      {:error, :lease_expired} ->
        match?({:ok, _}, Mesh.RateLease.acquire_lease(quota, node(), 1, opts)) and
          Mesh.RateLease.consume(quota, node(), 1, opts) == :ok

      _ -> false
    end
  catch
    :exit, _ -> false
  end

  defp start_job(state, target, wake, cold, timeout, waiters \\ []) do
    # Keep the worker linked so a gate restart cancels its outstanding RPC.
    {pid, ref} =
      :erlang.spawn_opt(fn -> exit({:wake_result, wake.()}) end, [:link, :monitor])

    timer = Process.send_after(self(), {:timeout, ref}, timeout)
    job = %{pid: pid, timer: timer, cold: cold, waiters: waiters}
    state = put_in(state.refs[ref], target)
    put_in(state.jobs[target], job)
  end

  defp within_caps?(state, keys, bytes) do
    is_integer(bytes) and bytes >= 0 and
      Enum.all?(keys, fn {scope, _} = key ->
        {count, total} = Map.get(state.usage, key, {0, 0})
        {max_count, max_bytes} = state.caps[scope]
        count < max_count and total + bytes <= max_bytes
      end)
  end

  defp update_usage(state, job, delta) do
    usage =
      Enum.reduce(job.keys, state.usage, fn key, usage ->
        {count, total} = Map.get(usage, key, {0, 0})

        if count + delta == 0,
          do: Map.delete(usage, key),
          else: Map.put(usage, key, {count + delta, total + delta * job.bytes})
      end)

    %{state | usage: usage}
  end

  @impl true
  def handle_info({:timeout, ref}, state) do
    # Keep the incarnation occupied until DOWN confirms the worker stopped.
    if target = state.refs[ref] do
      Process.exit(state.jobs[target].pid, :kill)
      {:noreply, put_in(state.jobs[target].timer, nil)}
    else
      {:noreply, state}
    end
  end

  def handle_info({:waiter_timeout, target, id}, state) do
    waiters = if job = state.jobs[target], do: job.waiters, else: []

    case Enum.split_with(waiters, &(&1.id == id)) do
      {[waiter], rest} ->
        GenServer.reply(waiter.from, timeout(waiter.kind))
        state = put_in(state.jobs[target].waiters, rest)
        {:noreply, update_usage(state, waiter, -1)}

      _ ->
        {:noreply, state}
    end
  end

  def handle_info({:EXIT, _, _}, state), do: {:noreply, state}

  def handle_info({:DOWN, ref, :process, _, reason}, state) do
    {target, refs} = Map.pop!(state.refs, ref)
    {job, jobs} = Map.pop!(state.jobs, target)
    if job.timer, do: Process.cancel_timer(job.timer)

    result =
      case reason do
        {:wake_result, :ok} -> {:ok, :awake}
        {:wake_result, {:ok, _} = result} -> result
        _ -> nil
      end

    # A browser can join a wake that has the short limit of a blocked request.
    # When that limit ends the wake, continue with the limit of the browser.
    expired = is_nil(job.timer) or match?({:wake_result, {:error, :timeout}}, reason)

    {retry, done} =
      if expired and not job.cold,
        do: Enum.split_with(job.waiters, &(&1.kind == :browser_nav)),
        else: {[], job.waiters}

    state =
      Enum.reduce(done, %{state | refs: refs, jobs: jobs}, fn waiter, state ->
        state = update_usage(state, waiter, -1)
        reply = (job.timer && result) || timeout(waiter.kind)

        if waiter.kind == :browser_nav do
          put_in(state.nav[waiter.nav], {reply, now() + 30_000})
        else
          GenServer.reply(waiter.from, reply)
          state
        end
      end)

    case retry do
      [] -> {:noreply, state}
      [%{wake: wake, timeout: limit} | _] -> {:noreply, start_job(state, target, wake, true, limit, retry)}
    end
  end

  def handle_info(:sweep, state) do
    now = now()
    :ets.select_delete(state.buckets, [{{:_, :_, :_, :"$1"}, [{:"=<", :"$1", now}], [true]}])

    nav =
      Map.reject(state.nav, fn {_, value} -> match?({_, deadline} when deadline <= now, value) end)

    Process.send_after(self(), :sweep, 30_000)
    {:noreply, %{state | nav: nav}}
  end
end
