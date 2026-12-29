defmodule Mesh.Audit do
  @moduledoc """
  Bounded, node-local audit spool. Admin writes need a sink acknowledgement.
  Live traffic can lose an event when the spool is full or unavailable.
  """
  use GenServer

  @max_pending 1_024
  @admin [:policy_reload, :explain, :admin]
  @ids ~w(tenant_id actor_id actor_uid activation_id session_id msg_id ask_id trace_id
          origin_id target_id from_id to_id request_id route_id)a

  # The app that a user launches has no UID yet. Its zone and name identify it.
  @launch_ids @ids ++ [:zone, :name]

  # One endpoint binds, rebinds and removes an alias. Its record must tell which.
  # A record of the app routes names the app as a launch does.
  @admin_ids @ids ++ [:operation, :zone, :name]

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  @spec record(atom(), map(), keyword()) :: :ok | {:error, :audit_unavailable}
  def record(action, event, opts \\ []) when is_atom(action) and is_map(event) do
    server = Keyword.get(opts, :server, Keyword.get(opts, :audit_server, __MODULE__))
    actions = Keyword.get(opts, :fail_closed_actions, @admin)
    entry = sanitize(event, action) |> Map.merge(%{action: action, recorded_at: DateTime.utc_now()})

    if action in @admin or action in actions do
      try do
        GenServer.call(server, {:record, entry}, Keyword.get(opts, :timeout, 4_000))
      catch
        :exit, _ ->
          emit(action, :unavailable, opts[:metrics_table])
          {:error, :audit_unavailable}
      end
    else
      # A slow or suspended spool must not park a live request. Drop new
      # events when the worker already has a backlog.
      with pid when is_pid(pid) <- GenServer.whereis(server),
           {:message_queue_len, count} when count < @max_pending <-
             Process.info(pid, :message_queue_len) do
        GenServer.cast(pid, {:record, entry})
      else
        _ -> emit(action, :dropped, opts[:metrics_table])
      end

      :ok
    end
  end

  @doc "Whether a record keeps this value. It drops any other one."
  @spec valid_id?(atom(), term()) :: boolean()
  def valid_id?(key, value) do
    is_binary(value) and byte_size(value) in 1..256 and Regex.match?(pattern(key), value)
  end

  @spec set_sink_status(:up | :down, GenServer.server()) :: :ok
  def set_sink_status(status, server \\ __MODULE__) when status in [:up, :down],
    do: GenServer.call(server, {:sink, status})

  @spec recent_events(GenServer.server()) :: [map()]
  def recent_events(server \\ __MODULE__), do: GenServer.call(server, :events)
  @spec clear(GenServer.server()) :: :ok
  def clear(server \\ __MODULE__), do: GenServer.call(server, :clear)

  @impl true
  def init(opts) do
    capacity = Keyword.get(opts, :capacity, 1_024)

    if is_integer(capacity) and capacity > 0 do
      {:ok,
       %{
         events: :queue.new(),
         size: 0,
         capacity: capacity,
         sink: Keyword.get(opts, :sink_status, :up),
         spool_dir: spool_dir(opts),
         sink_fun: opts[:sink_fun],
         metrics_table: opts[:metrics_table]
       }}
    else
      {:stop, :invalid_capacity}
    end
  end

  @impl true
  def handle_call({:record, entry}, _from, state) do
    if acknowledge(state, entry) != :ok do
      emit(entry.action, :unavailable, state.metrics_table)
      {:reply, {:error, :audit_unavailable}, state}
    else
      emit(entry.action, :ok, state.metrics_table)
      {:reply, :ok, append(state, entry)}
    end
  end

  def handle_call({:sink, status}, _from, state), do: {:reply, :ok, %{state | sink: status}}
  def handle_call(:events, _from, state), do: {:reply, :queue.to_list(state.events), state}

  def handle_call(:clear, _from, state),
    do: {:reply, :ok, %{state | events: :queue.new(), size: 0}}

  @impl true
  def handle_cast({:record, entry}, state) do
    result =
      if state.sink_fun || state.spool_dir.explicit do
        if acknowledge(state, entry) == :ok, do: :ok, else: :dropped
      else
        :ok
      end

    emit(entry.action, result, state.metrics_table)
    {:noreply, append(state, entry)}
  end

  # Without a mounted spool, still require an fsync for every admin action.
  # A deployment that needs retention across pod replacement mounts a directory.
  defp spool_dir(opts) do
    case opts[:spool_dir] || System.get_env("MESH_AUDIT_SPOOL_DIR") do
      nil ->
        id = Base.url_encode64(:crypto.strong_rand_bytes(16), padding: false)
        %{explicit: false, path: Path.join(System.tmp_dir!(), "mesh-audit-" <> id)}

      dir ->
        %{explicit: true, path: dir}
    end
  end

  defp acknowledge(%{sink: :down}, _), do: :error

  defp acknowledge(state, entry) do
    case state.sink_fun do
      nil -> write_entry(state.spool_dir.path, entry)
      fun when is_function(fun, 1) ->
        case fun.(entry) do
          :ok -> :ok
          {:ok, _} -> :ok
          _ -> :error
        end
    end
  rescue
    _ -> :error
  catch
    _, _ -> :error
  end

  defp write_entry(dir, entry) do
    with :ok <- File.mkdir_p(dir),
         {:ok, file} <- File.open(Path.join(dir, "audit.jsonl"), [:append, :binary, :raw]) do
      try do
        with :ok <- :file.write(file, [Jason.encode_to_iodata!(entry), "\n"]),
             do: :file.sync(file)
      after
        File.close(file)
      end
    end
  end

  defp emit(action, result, metrics_table) do
    :telemetry.execute([:mesh, :audit, :event], %{count: 1}, %{
      action: action,
      result: result,
      metrics_table: metrics_table
    })
  end

  defp append(state, entry) do
    events = if state.size == state.capacity, do: :queue.drop(state.events), else: state.events
    %{state | events: :queue.in(entry, events), size: min(state.size + 1, state.capacity)}
  end

  # Other identifiers refuse a dot, which keeps a JWT out. A zone comes from the
  # configuration, and Mesh.Config permits a dot there. An adapter can name a
  # service with colons, such as svc:<namespace>:<account>.
  defp pattern(:zone), do: ~r/\A[A-Za-z0-9_.-]{1,64}\z/
  defp pattern(:actor_id), do: ~r/\A[A-Za-z0-9_-]+(?::[A-Za-z0-9_-]+)*\z/
  defp pattern(_), do: ~r/\A[A-Za-z0-9_-]+\z/

  defp ids(:launch), do: @launch_ids
  defp ids(:admin), do: @admin_ids
  defp ids(_), do: @ids

  # Allow only scalar identifiers. Arbitrary nested fields can hide payloads
  # and credentials even when their parent key looks harmless.
  defp sanitize(event, action) do
    ids =
      for key <- ids(action),
          value = Map.get(event, key, Map.get(event, Atom.to_string(key))),
          valid_id?(key, value),
          into: %{},
          do: {key, value}

    case Map.get(event, :policy_version, Map.get(event, "policy_version")) do
      version when is_integer(version) and version >= 0 -> Map.put(ids, :policy_version, version)
      _ -> ids
    end
  end
end
