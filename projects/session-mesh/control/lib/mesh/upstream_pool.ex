defmodule Mesh.UpstreamPool do
  @moduledoc """
  Keeps idle HTTP/1.1 connections to sandboxes between two requests.

  A connection belongs to one process at a time. Checkout makes the request
  process the owner of the socket, so a kill of that process still closes the
  socket at once. The key names the caller, the target and the address, so no
  connection crosses a tenant, an actor or an activation of either side.

  Each move has two steps, and the pool records it before the owner changes:

      checkout:  reserve (pool owns) -> claim (caller owns)
      checkin:   offer (caller owns) -> transfer -> commit (pool owns)

  The pool monitors the caller between the steps. If the caller ends, gives up
  or takes too long, the pool closes the socket. The socket stays passive for
  the whole move, and the new owner reads it once before use: only a timeout
  shows that no byte and no close wait there.
  """
  use GenServer
  alias Mint.HTTP
  require Mint.HTTP

  # Shorter than the idle limits that are common in application servers.
  @idle_ms 4_000
  @per_key 32
  @max 1_024
  @handoff_ms 5_000

  def start_link(opts),
    do: GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))

  @doc "Move an idle connection to the caller. Returns nil when there is none."
  def checkout(pool, key, timeout \\ @handoff_ms) do
    with {_, _, _} = reserved <- reserve(pool, key, timeout), do: claim(reserved, timeout)
  end

  # The caller makes the reference, so it can release a reservation whose
  # answer it did not wait for. The pool still owns that socket.
  @doc false
  def reserve(pool, key, timeout \\ @handoff_ms) do
    case GenServer.whereis(pool) do
      pid when is_pid(pid) ->
        ref = make_ref()

        try do
          with {:ok, http} <- GenServer.call(pid, {:reserve, ref, key}, timeout),
               do: {pid, ref, http}
        catch
          :exit, _ ->
            GenServer.cast(pid, {:release, ref})
            nil
        end

      _ ->
        nil
    end
  end

  # The caller knows the socket now, so it closes it after any failure, no
  # matter which of the two processes owns it at that time.
  @doc false
  def claim({pid, ref, http}, timeout \\ @handoff_ms) do
    with :ok <- GenServer.call(pid, {:claim, ref}, timeout),
         true <- quiet?(http),
         {:ok, http} <- HTTP.set_mode(http, :active) do
      http
    else
      _ ->
        HTTP.close(http)
        nil
    end
  catch
    :exit, _ ->
      HTTP.close(http)
      nil
  end

  @doc "Give a connection back after a complete response. Closes it if it is not clean."
  def checkin(pool, key, http) do
    with {pid, ref} <- offer(pool, key, http), do: GenServer.cast(pid, {:commit, ref})
    :ok
  end

  # The offer leaves before the transfer, so the pool knows each socket that it
  # can own. A cast is enough, and the response does not wait for the pool.
  @doc false
  def offer(pool, key, http) do
    with true <- clean?(http),
         pid when is_pid(pid) <- GenServer.whereis(pool),
         {:ok, http} <- HTTP.set_mode(http, :passive),
         true <- quiet?(http),
         ref = make_ref(),
         :ok <- GenServer.cast(pid, {:offer, ref, self(), key, http}),
         {:ok, _} <- HTTP.controlling_process(http, pid) do
      {pid, ref}
    else
      _ ->
        HTTP.close(http)
        nil
    end
  end

  # Bytes after the response would become the answer of the next request.
  defp clean?(http),
    do: HTTP.open?(http) and HTTP.open_request_count(http) == 0 and Map.get(http, :buffer) == ""

  # Call this in passive mode only. Bytes can wait in the mailbox from before
  # the change of mode, and in the socket from after it.
  defp quiet?(http),
    do: not signalled?(http) and unread(HTTP.get_socket(http)) == {:error, :timeout}

  defp unread(socket) when is_port(socket), do: :gen_tcp.recv(socket, 0, 0)
  defp unread(socket), do: :ssl.recv(socket, 0, 0)

  defp signalled?(http) do
    receive do
      message when HTTP.is_connection_message(http, message) -> true
    after
      0 -> false
    end
  end

  @impl true
  def init(opts) do
    state = %{
      idle: %{},
      keys: %{},
      # Reference => a connection between two owners.
      pending: %{},
      idle_ms: opts[:upstream_idle_ms] || @idle_ms,
      handoff_ms: opts[:upstream_handoff_ms] || @handoff_ms
    }

    schedule(state)
    {:ok, state}
  end

  @impl true
  def handle_call({:reserve, ref, key}, {pid, _}, state) do
    case take(state, key) do
      {nil, state} -> {:reply, nil, state}
      {http, state} -> {:reply, {:ok, http}, hold(state, ref, pid, key, http)}
    end
  end

  def handle_call({:claim, ref}, {pid, _}, state) do
    {held, state} = settle(state, ref)

    with {_, http} <- held,
         {:ok, _} <- HTTP.controlling_process(http, pid) do
      {:reply, :ok, state}
    else
      _ ->
        discard(held)
        {:reply, :gone, state}
    end
  end

  @impl true
  def handle_cast({:offer, ref, pid, key, http}, state),
    do: {:noreply, hold(state, ref, pid, key, http)}

  def handle_cast({:release, ref}, state), do: {:noreply, release(state, ref)}

  def handle_cast({:commit, ref}, state) do
    case settle(state, ref) do
      {{key, http}, state} -> {:noreply, keep(state, key, http)}
      {nil, state} -> {:noreply, state}
    end
  end

  defp keep(state, key, http) do
    conns = Map.get(state.idle, key, [])

    # Active mode reports a close by the server while the connection is idle.
    with true <- length(conns) < @per_key and map_size(state.keys) < @max,
         {:ok, http} <- HTTP.set_mode(http, :active) do
      %{
        state
        | idle: Map.put(state.idle, key, [{http, now()} | conns]),
          keys: Map.put(state.keys, HTTP.get_socket(http), key)
      }
    else
      _ ->
        HTTP.close(http)
        state
    end
  end

  # The tag puts the reference in the message, also when the caller is dead.
  defp hold(state, ref, pid, key, http) do
    monitor = Process.monitor(pid, tag: {:caller_down, ref})
    timer = Process.send_after(self(), {:overdue, ref}, state.handoff_ms)
    put_in(state.pending[ref], {key, http, monitor, timer})
  end

  defp settle(state, ref) do
    case pop_in(state.pending[ref]) do
      {{key, http, monitor, timer}, state} ->
        Process.demonitor(monitor, [:flush])
        Process.cancel_timer(timer)
        {{key, http}, state}

      {nil, state} ->
        {nil, state}
    end
  end

  defp release(state, ref) do
    {held, state} = settle(state, ref)
    discard(held)
    state
  end

  defp discard(nil), do: :ok
  defp discard({_, http}), do: HTTP.close(http)

  @impl true
  def handle_info(:sweep, state) do
    schedule(state)
    limit = now() - state.idle_ms

    old = for {_, conns} <- state.idle, {http, since} <- conns, since <= limit, do: http
    {:noreply, Enum.reduce(old, state, &drop(&2, HTTP.get_socket(&1)))}
  end

  def handle_info({:overdue, ref}, state), do: {:noreply, release(state, ref)}
  def handle_info({{:caller_down, ref}, _, _, _, _}, state), do: {:noreply, release(state, ref)}

  # A close, an error or unexpected bytes all end an idle connection.
  def handle_info(message, state) when is_tuple(message) and tuple_size(message) > 1,
    do: {:noreply, drop(state, elem(message, 1))}

  def handle_info(_, state), do: {:noreply, state}

  defp take(state, key) do
    case state.idle[key] do
      [{http, since} | _] ->
        state = forget(state, HTTP.get_socket(http))

        with true <- now() - since < state.idle_ms,
             {:ok, http} <- HTTP.set_mode(http, :passive),
             true <- quiet?(http) do
          {http, state}
        else
          _ ->
            HTTP.close(http)
            take(state, key)
        end

      nil ->
        {nil, state}
    end
  end

  defp drop(state, socket) do
    with key when key != nil <- state.keys[socket],
         {http, _} <- Enum.find(state.idle[key], fn {http, _} -> HTTP.get_socket(http) == socket end) do
      HTTP.close(http)
    end

    forget(state, socket)
  end

  defp forget(state, socket) do
    case Map.pop(state.keys, socket) do
      {nil, _} ->
        state

      {key, keys} ->
        left = Enum.reject(state.idle[key], fn {http, _} -> HTTP.get_socket(http) == socket end)
        idle = if left == [], do: Map.delete(state.idle, key), else: Map.put(state.idle, key, left)
        %{state | idle: idle, keys: keys}
    end
  end

  defp schedule(state), do: Process.send_after(self(), :sweep, max(div(state.idle_ms, 4), 10))
  defp now, do: System.monotonic_time(:millisecond)
end
