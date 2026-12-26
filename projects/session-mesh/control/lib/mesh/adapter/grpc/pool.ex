defmodule Mesh.Adapter.GRPC.Pool do
  @moduledoc """
  Keeps a fixed set of HTTP/2 channels to the runtime adapter. Callers read a
  channel from ETS, so no request waits for this process. Without a live
  channel, `Mesh.Adapter.GRPC` opens a connection for that one call.
  """
  use GenServer
  alias GRPC.Client.Connection

  @size 8
  @check_ms 1_000
  # A new connection reads the TLS files again and can reach a new server pod.
  # If the renewal fails, the old channel still ends at this age, because the
  # server may no longer pass verification.
  @max_age_ms 900_000
  # A replaced channel stays open for the calls that it still carries.
  @drain_ms 30_000
  @connect_ms 5_000
  @max_backoff_ms 5_000
  @empty %{channel: nil, monitor: nil, renew: 0, expires: 0, task: nil, pending: nil, attempt: 0}

  def start_link(opts), do: GenServer.start_link(__MODULE__, opts, name: opts[:name])

  @doc "Return a live channel to this endpoint whose ref is not in `tried`."
  def checkout(pool, endpoint, tried) do
    case :ets.lookup(pool, :pool) do
      [{:pool, ^endpoint, size}] ->
        first = rem(System.unique_integer([:positive]), size)

        Enum.find_value(first..(first + size - 1), fn n ->
          case :ets.lookup(pool, rem(n, size)) do
            [{_, channel}] -> if channel.ref not in tried, do: channel
            [] -> nil
          end
        end)

      _ ->
        nil
    end
  rescue
    ArgumentError -> nil
  end

  @doc "Tell the pool that a call lost its channel or got no reply before its deadline."
  def report(pool, ref, reason), do: GenServer.cast(pool, {:report, ref, reason})

  @impl true
  def init(opts) do
    # terminate/2 must run, because the gRPC application supervises the channels.
    Process.flag(:trap_exit, true)
    size = opts[:size] || @size
    table = :ets.new(opts[:name], [:named_table, read_concurrency: true])
    :ets.insert(table, {:pool, opts[:endpoint], size})

    state = %{
      table: table,
      opts: opts,
      slots: Map.new(0..(size - 1), &{&1, @empty}),
      retired: MapSet.new()
    }

    schedule_check(state)
    {:ok, Enum.reduce(0..(size - 1), state, &connect(&2, &1))}
  end

  @impl true
  def handle_cast({:report, ref, reason}, state) do
    case Enum.find(state.slots, fn {_, s} -> s.channel && s.channel.ref == ref end) do
      nil -> {:noreply, state}
      # A peer that vanished leaves the socket open, so a missed deadline is enough.
      {slot, _} when reason == :timeout -> {:noreply, replace(state, slot, @drain_ms)}
      {slot, s} -> {:noreply, if(open?(s.channel), do: state, else: replace(state, slot, 0))}
    end
  end

  @impl true
  def handle_info(:check, state) do
    schedule_check(state)
    now = now()

    {:noreply,
     Enum.reduce(state.slots, state, fn {slot, s}, state ->
       cond do
         is_nil(s.channel) -> state
         not open?(s.channel) -> replace(state, slot, 0)
         s.expires <= now -> replace(state, slot, @drain_ms)
         s.renew <= now -> connect(state, slot)
         true -> state
       end
     end)}
  end

  def handle_info({:retry, slot}, state), do: {:noreply, state |> put(slot, task: nil) |> connect(slot)}

  def handle_info({:close, ref}, state) do
    spawn(fn -> disconnect(ref) end)
    {:noreply, %{state | retired: MapSet.delete(state.retired, ref)}}
  end

  def handle_info({ref, result}, state) when is_reference(ref) do
    Process.demonitor(ref, [:flush])

    case {find(state, ref), result} do
      {nil, _} -> {:noreply, state}
      {slot, {:ok, channel}} -> {:noreply, install(state, slot, channel)}
      {slot, _} -> {:noreply, retry(state, slot)}
    end
  end

  def handle_info({:DOWN, ref, :process, _, _}, state) do
    slot = find(state, ref)

    cond do
      is_nil(slot) -> {:noreply, state}
      state.slots[slot].monitor == ref -> {:noreply, replace(state, slot, 0)}
      true -> {:noreply, retry(state, slot)}
    end
  end

  def handle_info(_, state), do: {:noreply, state}

  @impl true
  def terminate(_, state) do
    slots = Map.values(state.slots)
    for %{task: %Task{} = task} <- slots, do: Task.shutdown(task, :brutal_kill)
    refs = for(%{channel: %{ref: ref}} <- slots, do: ref) ++ for(%{pending: ref} <- slots, ref, do: ref)

    (refs ++ MapSet.to_list(state.retired))
    |> Task.async_stream(&disconnect/1, max_concurrency: 32, timeout: 4_000, on_timeout: :kill_task)
    |> Stream.run()
  end

  # The connection keeps the name of its attempt, so an attempt that this
  # process abandons can still be closed.
  defp connect(%{opts: opts} = state, slot) do
    if state.slots[slot].task do
      state
    else
      name = make_ref()
      task = Task.async(fn -> Mesh.Adapter.GRPC.connect(opts, @connect_ms, name: name) end)
      put(state, slot, task: task, pending: name)
    end
  end

  defp install(state, slot, channel) do
    :ets.insert(state.table, {slot, channel})
    state = retire(state, slot, @drain_ms)
    age = state.opts[:max_age_ms] || @max_age_ms

    put(state, slot,
      channel: channel,
      monitor: Process.monitor(channel.adapter_payload.conn_pid),
      # Spread the renewals, so the slots do not all reconnect at one time.
      renew: now() + div(age * 3, 4) + :rand.uniform(div(age, 8) + 1),
      expires: now() + age,
      task: nil,
      pending: nil,
      attempt: 0
    )
  end

  defp retry(state, slot) do
    %{attempt: attempt, pending: pending} = state.slots[slot]
    spawn(fn -> disconnect(pending) end)
    delay = min(100 * Integer.pow(2, min(attempt, 6)), @max_backoff_ms)
    Process.send_after(self(), {:retry, slot}, div(delay, 2) + :rand.uniform(div(delay, 2)))
    put(state, slot, task: :backoff, pending: nil, attempt: attempt + 1)
  end

  defp replace(state, slot, drain) do
    :ets.delete(state.table, slot)
    state |> retire(slot, drain) |> connect(slot)
  end

  defp retire(state, slot, drain) do
    case state.slots[slot] do
      %{channel: nil} ->
        state

      %{channel: %{ref: ref}, monitor: monitor} ->
        Process.demonitor(monitor, [:flush])
        Process.send_after(self(), {:close, ref}, drain)
        put(%{state | retired: MapSet.put(state.retired, ref)}, slot, channel: nil, monitor: nil)
    end
  end

  # Mint keeps the process of a closed connection alive, so a monitor alone
  # does not see that the server went away.
  defp open?(%{adapter_payload: %{conn_pid: pid}}) do
    Mint.HTTP.open?(:sys.get_state(pid, 1_000).conn)
  catch
    :exit, _ -> false
  end

  defp disconnect(ref) do
    Connection.disconnect(ref)
    :ok
  catch
    :exit, _ -> :ok
  end

  defp find(state, ref) do
    Enum.find_value(state.slots, fn {slot, s} ->
      if s.monitor == ref or match?(%Task{ref: ^ref}, s.task), do: slot
    end)
  end

  defp put(state, slot, changes),
    do: update_in(state.slots[slot], &Map.merge(&1, Map.new(changes)))

  defp schedule_check(state),
    do: Process.send_after(self(), :check, state.opts[:check_ms] || @check_ms)

  defp now, do: System.monotonic_time(:millisecond)
end
