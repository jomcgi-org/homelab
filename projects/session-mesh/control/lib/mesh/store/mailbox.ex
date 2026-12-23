defmodule Mesh.Store.Snapshot do
  @moduledoc false
  alias Mesh.Store.PgWire

  @stale_ms 30_000

  # Both journals use exclusive creation. Serialize reclaimers separately
  # and recheck the same inode before removing it. An interrupted recovery
  # leaves a guard subject to the same stale-owner check.
  def locked(path, fun) do
    lock = path <> ".lock"

    case File.open(lock, [:write, :exclusive]) do
      {:ok, file} ->
        hold(lock, file, fun)

      {:error, :eexist} ->
        reclaim(lock, fun)

      error ->
        error
    end
  end

  defp hold(lock, file, fun) do
    owner = "#{System.pid()}:#{System.system_time(:millisecond)}\n"

    try do
      with :ok <- IO.binwrite(file, owner), do: fun.()
    after
      File.close(file)
      if File.read(lock) == {:ok, owner}, do: File.rm(lock)
    end
  end

  defp reclaim(lock, fun) do
    with {:ok, stat} <- File.stat(lock, time: :posix),
         true <- stale_lock?(lock, stat) do
      locked(lock, fn ->
        with {:ok, current} <- File.stat(lock, time: :posix),
             true <- current.inode == stat.inode and stale_lock?(lock, current),
             :ok <- File.rm(lock) do
          # A new writer can still win the exclusive create. Never reclaim
          # a second time while holding the recovery guard.
          case File.open(lock, [:write, :exclusive]) do
            {:ok, file} -> hold(lock, file, fun)
            {:error, :eexist} -> {:error, :busy}
            error -> error
          end
        else
          _ -> {:error, :busy}
        end
      end)
    else
      _ -> {:error, :busy}
    end
  end

  defp stale_lock?(lock, stat) do
    now = System.system_time(:millisecond)

    with {:ok, contents} <- File.read(lock),
         [_, pid, timestamp] <- Regex.run(~r/\A([0-9]+):([0-9]+)\n?\z/, contents) do
      now - String.to_integer(timestamp) > @stale_ms or
        (:os.type() == {:unix, :linux} and File.dir?("/proc/self") and
           not File.exists?("/proc/" <> pid))
    else
      # A crash can precede the PID write. Never reclaim a fresh empty file.
      _ -> now - stat.mtime * 1_000 > @stale_ms
    end
  end

  # A failed write never replaces the last snapshot.
  def write(path, term) do
    temp = path <> ".tmp"

    with :ok <- File.write(temp, :erlang.term_to_binary(term), [:binary, :sync]),
         :ok <- File.rename(temp, path) do
      :ok
    else
      error ->
        File.rm(temp)
        error
    end
  end

  def read(path) do
    case File.read(path) do
      {:ok, bytes} -> decode(bytes)
      {:error, :enoent} -> :not_found
      error -> error
    end
  end

  def encode(term), do: term |> :erlang.term_to_binary() |> Base.encode64()

  def decode64(value) do
    case Base.decode64(value) do
      {:ok, bytes} -> decode(bytes)
      :error -> {:error, :invalid_snapshot}
    end
  end

  defp decode(bytes) do
    {:ok, :erlang.binary_to_term(bytes, [:safe])}
  rescue
    ArgumentError -> {:error, :invalid_snapshot}
  end

  def child_spec(module, opts) do
    opts =
      case Keyword.pop(opts, :dsn) do
        {nil, rest} -> rest
        {dsn, rest} -> Keyword.put_new(rest, :dsn_fn, fn -> dsn end)
      end

    %{id: module, start: {module, :start_link, [opts]}}
  end

  def postgres(opts, schema) do
    dsn =
      cond do
        is_function(opts[:dsn_fn], 0) -> opts[:dsn_fn]
        is_binary(opts[:dsn_env]) -> fn -> System.get_env(opts[:dsn_env]) end
        true -> fn -> opts[:dsn] end
      end

    with {:ok, socket} <- connect(dsn),
         {:ok, []} <- PgWire.query(socket, schema) do
      {:ok, {:postgres, dsn, socket}}
    else
      {:error, reason} -> {:stop, reason}
    end
  end

  defp connect(dsn) do
    PgWire.connect(dsn.())
  rescue
    _ -> {:error, :invalid_dsn}
  catch
    _, _ -> {:error, :invalid_dsn}
  end

  # Discard a failed connection. Do not retry an ambiguous write.
  def query(state, sql, parse \\ fn [] -> :ok end)

  def query({:postgres, dsn, nil} = state, sql, parse) do
    case connect(dsn) do
      {:ok, socket} -> query({:postgres, dsn, socket}, sql, parse)
      error -> {:reply, error, state}
    end
  end

  def query({:postgres, dsn, socket} = state, sql, parse) do
    case PgWire.query(socket, sql) do
      {:ok, rows} ->
        {:reply, parse.(rows), state}

      error ->
        PgWire.close(socket)
        {:reply, error, {:postgres, dsn, nil}}
    end
  end
end

defmodule Mesh.Store.Mailbox do
  @moduledoc "One snapshot per durable actor, keyed by tenant and actor UID."
  use GenServer
  alias Mesh.Store.Snapshot
  import Mesh.Store.PgWire, only: [quote_literal: 1]

  @schema """
  CREATE TABLE IF NOT EXISTS mesh_mailboxes (
    tenant_id TEXT, actor_uid TEXT, payload_b64 TEXT NOT NULL, updated_at_ms BIGINT NOT NULL,
    PRIMARY KEY (tenant_id, actor_uid)
  )
  """

  def child_spec(opts), do: Snapshot.child_spec(__MODULE__, opts)

  def start_link(opts \\ []),
    do: GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))

  @spec save(String.t(), String.t(), map(), keyword()) :: :ok | {:error, term()}
  def save(tenant, uid, snapshot, opts \\ []) when is_map(snapshot),
    do: call(opts, {tenant, uid}, {:save, snapshot})

  @spec load(String.t(), String.t(), keyword()) :: {:ok, map()} | :not_found | {:error, term()}
  def load(tenant, uid, opts \\ []), do: call(opts, {tenant, uid}, :load)

  @spec delete(String.t(), String.t(), keyword()) :: :ok | {:error, term()}
  def delete(tenant, uid, opts \\ []), do: call(opts, {tenant, uid}, :delete)

  defp call(opts, key, op) do
    server = opts[:mailbox_store] || opts[:server] || opts[:name] || __MODULE__
    GenServer.call(server, {key, op}, :infinity)
  end

  @impl true
  def init(opts) do
    case Keyword.get(opts, :backend, :memory) do
      :memory ->
        {:ok, %{}}

      :disk ->
        if dir = opts[:data_dir] do
          path = Path.join(dir, "mailboxes")
          File.mkdir_p!(path)
          {:ok, {:disk, path}}
        else
          {:stop, :missing_data_dir}
        end

      :postgres ->
        Snapshot.postgres(opts, @schema)

      _ ->
        {:stop, :unsupported_mailbox_backend}
    end
  end

  @impl true
  def format_status(status), do: %{status | state: :redacted}

  @impl true
  def handle_call({key, op}, _, state) when is_map(state) do
    case op do
      {:save, snapshot} -> {:reply, :ok, Map.put(state, key, snapshot)}
      :load -> {:reply, Map.fetch(state, key) |> missing(), state}
      :delete -> {:reply, :ok, Map.delete(state, key)}
    end
  end

  def handle_call({key, op}, _, {:disk, dir} = state) do
    name = :crypto.hash(:sha256, :erlang.term_to_binary(key)) |> Base.url_encode64(padding: false)
    path = Path.join(dir, name)

    result =
      case op do
        {:save, snapshot} ->
          Snapshot.locked(path, fn ->
            with {:ok, next} <- advance(Snapshot.read(path), snapshot) do
              Snapshot.write(path, next)
            end
          end)

        :load ->
          Snapshot.read(path)

        :delete ->
          Snapshot.locked(path, fn -> remove(path) end)
      end

    {:reply, result, state}
  end

  def handle_call({{tenant, uid}, op}, _, {:postgres, _, _} = state) do
    tenant = quote_literal(tenant)
    uid = quote_literal(uid)
    where = "WHERE tenant_id = #{tenant} AND actor_uid = #{uid}"

    case op do
      {:save, snapshot} ->
        # Compare the exact encoded snapshot as well as the epoch/revision.
        # This works with rows written before revisions were introduced.
        case Snapshot.query(state, "SELECT payload_b64 FROM mesh_mailboxes #{where}", & &1) do
          {:reply, rows, state} when is_list(rows) ->
            previous = case rows do
              [] -> :not_found
              [[encoded]] -> Snapshot.decode64(encoded)
            end

            case advance(previous, snapshot) do
              {:ok, next} ->
                payload = Snapshot.encode(next)
                now = System.system_time(:millisecond)

                sql =
                  case rows do
                    [] ->
                      """
                      INSERT INTO mesh_mailboxes VALUES (#{tenant}, #{uid}, '#{payload}', #{now})
                      ON CONFLICT DO NOTHING RETURNING 1
                      """

                    [[encoded]] ->
                      """
                      UPDATE mesh_mailboxes SET payload_b64 = '#{payload}', updated_at_ms = #{now}
                      #{where} AND payload_b64 = #{quote_literal(encoded)} RETURNING 1
                      """
                  end

                Snapshot.query(state, sql, fn
                  [["1"]] -> :ok
                  [] -> {:error, :stale_revision}
                end)

              error ->
                {:reply, error, state}
            end

          error ->
            error
        end

      :load ->
        Snapshot.query(state, "SELECT payload_b64 FROM mesh_mailboxes #{where}", fn
          [] -> :not_found
          [[payload]] -> Snapshot.decode64(payload)
        end)

      :delete ->
        Snapshot.query(state, "DELETE FROM mesh_mailboxes #{where}")
    end
  rescue
    ArgumentError -> {:reply, {:error, :invalid_identity}, state}
  end

  # Writers submit the revision they read. Only a successful commit advances it.
  defp advance(:not_found, snapshot), do: advance({:ok, %{}}, snapshot)
  defp advance({:error, _} = error, _), do: error

  defp advance({:ok, saved}, snapshot) do
    epoch = Map.get(snapshot, :session_epoch, 0)
    revision = Map.get(snapshot, :revision, 0)

    cond do
      not is_integer(epoch) or epoch < Map.get(saved, :session_epoch, 0) ->
        {:error, :stale_epoch}

      revision != Map.get(saved, :revision, 0) or not is_integer(revision) ->
        {:error, :stale_revision}

      true ->
        {:ok, Map.put(snapshot, :revision, revision + 1)}
    end
  end

  defp missing(:error), do: :not_found
  defp missing(found), do: found

  defp remove(path) do
    case File.rm(path) do
      {:error, :enoent} -> :ok
      result -> result
    end
  end
end
