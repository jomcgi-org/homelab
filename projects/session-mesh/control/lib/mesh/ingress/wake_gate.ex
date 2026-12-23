defmodule Mesh.Ingress.WakeGate do
  @moduledoc """
  Bounds parked requests before starting any wake. Only the runtime wake
  callback runs in the worker. The gateway retains the original request.
  """
  use GenServer
  alias Mesh.Ingress.{Browser, Headers, Login}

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
          {:ok, :awake} | {:respond, integer(), Headers.t(), binary()}
  def handle_parked(method, headers, route, principal, wake_fn, opts \\ []) do
    with :ok <- check_handoff(method, opts[:handed_off]) do
      if Browser.wake_click_required?(headers) and
           not Login.wake_click_confirmed?(route.route_id, principal.actor_id, opts) do
        {:respond, 200, @html, @click}
      else
        actor = {principal.tenant_id, principal.actor_id}
        target = {route.route_id, Map.get(route, :activation_id), Map.get(route, :route_epoch)}
        bytes = parked_bytes(headers, opts)
        kind = classify(method, headers)

        GenServer.call(
          server(opts),
          {:park, actor, target, bytes, kind, wake_fn, opts[:wake_timeout_ms]},
          :infinity
        )
      end
    end
  end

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

  @impl true
  def init(opts) do
    Process.flag(:trap_exit, true)
    limits = if opts[:config], do: opts[:config].limits, else: %{}

    caps = %{
      actor:
        {opts[:max_parked_per_principal] || 8, opts[:max_parked_bytes_per_principal] || 1_048_576},
      route: {opts[:max_parked_per_route] || 64, opts[:max_parked_bytes_per_route] || 8_388_608}
    }

    Process.send_after(self(), :sweep, 30_000)

    {:ok,
     %{
       jobs: %{},
       usage: %{},
       nav: %{},
       caps: caps,
       timeout: opts[:wake_timeout_ms] || limits[:wake_timeout_ms] || 15_000,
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

    {:reply, credits >= window, state}
  end

  def handle_call({:park, actor, {id, _, _} = target, bytes, kind, wake, timeout}, from, state) do
    keys = [actor: actor, route: id]
    nav = {actor, target}
    pending = if kind == :browser_nav, do: state.nav[nav]
    now = now()

    cond do
      pending == :pending ->
        {:reply, splash(), state}

      match?({_, expires} when expires > now, pending) ->
        {result, _} = pending
        {:reply, result, %{state | nav: Map.delete(state.nav, nav)}}

      map_size(state.jobs) >= state.max_jobs or not within_caps?(state, keys, bytes) ->
        {:reply, {:respond, 429, [@robots], "overloaded"}, state}

      true ->
        # A gate restart must also stop outstanding runtime calls. A failed
        # worker cannot take down other parked requests.
        {pid, ref} =
          :erlang.spawn_opt(
            fn ->
              result = wake.()
              if result == :ok or match?({:ok, _}, result), do: exit(:awake)
            end,
            [:link, :monitor]
          )

        timer = Process.send_after(self(), {:timeout, ref}, timeout || state.timeout)

        job = %{
          pid: pid,
          timer: timer,
          from: from,
          kind: kind,
          keys: keys,
          bytes: bytes,
          nav: nav
        }

        state = update_usage(state, job, 1)
        state = put_in(state.jobs[ref], job)

        if kind == :browser_nav do
          {:reply, splash(), put_in(state.nav[nav], :pending)}
        else
          {:noreply, state}
        end
    end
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
    if job = state.jobs[ref] do
      Process.exit(job.pid, :kill)
      Process.demonitor(ref, [:flush])
    end

    finish(ref, false, state)
  end

  def handle_info({:EXIT, _, _}, state), do: {:noreply, state}

  def handle_info({:DOWN, ref, :process, _, reason}, state),
    do: finish(ref, reason == :awake, state)

  def handle_info(:sweep, state) do
    now = now()
    :ets.select_delete(state.buckets, [{{:_, :_, :_, :"$1"}, [{:"=<", :"$1", now}], [true]}])

    nav =
      Map.reject(state.nav, fn {_, value} -> match?({_, deadline} when deadline <= now, value) end)

    Process.send_after(self(), :sweep, 30_000)
    {:noreply, %{state | nav: nav}}
  end

  defp finish(ref, success, state) do
    case Map.pop(state.jobs, ref) do
      {nil, _} ->
        {:noreply, state}

      {job, jobs} ->
        Process.cancel_timer(job.timer)
        state = update_usage(%{state | jobs: jobs}, job, -1)
        result = if success, do: {:ok, :awake}, else: timeout(job.kind)

        if job.kind == :browser_nav do
          {:noreply, put_in(state.nav[job.nav], {result, now() + 30_000})}
        else
          GenServer.reply(job.from, result)
          {:noreply, state}
        end
    end
  end
end
