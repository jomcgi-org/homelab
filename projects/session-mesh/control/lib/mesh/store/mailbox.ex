defmodule Mesh.Store.Snapshot do
  @moduledoc false
  alias Mesh.Store.PgWire

  # Never unlink the lock inode. The helper holds flock until its stdin
  # closes, including when the owning BEAM process or the VM dies.
  def locked(path, fun) do
    with {:ok, port} <- open_lock(path <> ".lock") do
      receive do
        {^port, {:data, {:eol, "locked"}}} ->
          try do
            fun.()
          after
            release(port)
          end

        {^port, {:exit_status, 1}} ->
          {:error, :busy}

        {^port, {:exit_status, _}} ->
          {:error, :lock_unavailable}
      after
        5_000 ->
          close(port)
          {:error, :lock_unavailable}
      end
    end
  end

  defp open_lock(lock) do
    case System.find_executable("flock") do
      nil ->
        {:error, :lock_unavailable}

      flock ->
        # Pass the path as an argument, never as shell code. -n rejects
        # concurrent writers even when the owner has paused indefinitely.
        args = ["-x", "-n", Path.absname(lock), "/bin/sh", "-c", "echo locked; read release"]
        {:ok, Port.open({:spawn_executable, flock}, [:binary, :exit_status, {:line, 32}, args: args])}
    end
  rescue
    ErlangError -> {:error, :lock_unavailable}
  end

  defp release(port) do
    # Wait for the kernel to drop the lock before the next sequential write.
    Port.command(port, "\n")

    receive do
      {^port, {:exit_status, _}} -> :ok
    after
      5_000 -> close(port)
    end
  rescue
    ArgumentError -> :ok
  end

  defp close(port) do
    Port.close(port)
  rescue
    ArgumentError -> :ok
  end

  # A failed write never replaces the last snapshot.
  def write(path, term) do
    temp = path <> ".tmp.#{System.pid()}.#{System.unique_integer([:positive])}"

    with :ok <- File.write(temp, :erlang.term_to_binary(term), [:binary, :sync, :exclusive]),
         :ok <- File.rename(temp, path) do
      :ok
    else
      {:error, :eexist} = error ->
        error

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
  );
  ALTER TABLE mesh_mailboxes ADD COLUMN IF NOT EXISTS parked_until BIGINT;
  CREATE INDEX IF NOT EXISTS mesh_parked_actors ON mesh_mailboxes (tenant_id, actor_uid)
    WHERE parked_until IS NOT NULL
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
  def delete(tenant, uid, opts \\ []), do: call(opts, {tenant, uid}, {:delete, opts[:fence]})

  # Keyset pagination bounds both the result size and the work per loader turn.
  def parked_page(cursor, opts), do: call(opts, :parked, {:page, cursor})
  @page_size 32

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
  def handle_call({:parked, {:page, cursor}}, _, {:postgres, _, _} = state) do
    after_key =
      case cursor do
        nil -> ""
        {tenant, uid} -> "AND (tenant_id, actor_uid) > (#{quote_literal(tenant)}, #{quote_literal(uid)})"
      end

    sql = """
    SELECT tenant_id, actor_uid, parked_until FROM mesh_mailboxes
    WHERE parked_until IS NOT NULL #{after_key}
    ORDER BY tenant_id, actor_uid LIMIT #{@page_size}
    """

    Snapshot.query(state, sql, fn rows ->
      keys = for [tenant, uid, deadline] <- rows, do: {{tenant, uid}, String.to_integer(deadline)}
      {:ok, keys, if(length(keys) == @page_size, do: elem(List.last(keys), 0))}
    end)
  end

  def handle_call({:parked, {:page, cursor}}, _, {:disk, dir} = state) do
    files = cursor || Enum.reject(File.ls!(dir), &String.contains?(&1, "."))

    {page, rest} = Enum.split(files, @page_size)

    keys =
      for name <- page,
          {:ok, %{principal: p, parked_until: deadline}} <- [unpack(Snapshot.read(Path.join(dir, name)))],
          is_integer(deadline),
          do: {{p.tenant_id, Mesh.Principal.actor_uid(p)}, deadline}

    {:reply, {:ok, keys, if(rest != [], do: rest)}, state}
  end

  def handle_call({key, op}, _, state) when is_map(state) do
    case op do
      {:save, snapshot} -> {:reply, :ok, Map.put(state, key, snapshot)}
      :load -> {:reply, Map.fetch(state, key) |> missing(), state}
      {:delete, _} -> {:reply, :ok, Map.delete(state, key)}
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
              Snapshot.write(path, pack(next))
            end
          end)

        :load ->
          unpack(Snapshot.read(path))

        {:delete, fence} ->
          Snapshot.locked(path, fn ->
            with :ok <- matches?(Snapshot.read(path), fence), do: remove(path)
          end)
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
                payload = Snapshot.encode(pack(next))
                now = System.system_time(:millisecond)
                deadline = if is_integer(next[:parked_until]), do: next.parked_until, else: "NULL"

                sql =
                  case rows do
                    [] ->
                      """
                      INSERT INTO mesh_mailboxes (tenant_id, actor_uid, payload_b64, updated_at_ms, parked_until)
                      VALUES (#{tenant}, #{uid}, '#{payload}', #{now}, #{deadline})
                      ON CONFLICT DO NOTHING RETURNING 1
                      """

                    [[encoded]] ->
                      """
                      UPDATE mesh_mailboxes SET payload_b64 = '#{payload}', updated_at_ms = #{now}, parked_until = #{deadline}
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
          [[payload]] -> unpack(Snapshot.decode64(payload))
        end)

      {:delete, nil} ->
        Snapshot.query(state, "DELETE FROM mesh_mailboxes #{where}")

      {:delete, fence} ->
        case Snapshot.query(state, "SELECT payload_b64 FROM mesh_mailboxes #{where}", & &1) do
          {:reply, [[encoded]], state} ->
            case matches?(Snapshot.decode64(encoded), fence) do
              :ok ->
                sql = "DELETE FROM mesh_mailboxes #{where} AND payload_b64 = #{quote_literal(encoded)} RETURNING 1"
                Snapshot.query(state, sql, fn
                  [["1"]] -> :ok
                  [] -> {:error, :stale_revision}
                end)

              error -> {:reply, error, state}
            end

          {:reply, [], state} -> {:reply, :ok, state}
          error -> error
        end
    end
  rescue
    ArgumentError -> {:reply, {:error, :invalid_identity}, state}
  end

  # The previous release reads the outer term with [:safe]. Keep its inbox
  # usable and hide new atoms (including message fields) in an opaque binary.
  @metadata ~w(principal topics state parked_until idle_deadline suspend_at suspended_at
               wake wake_target wake_failures wake_history empty_wakes woke followup_hops
               followup_until empty_until retry_at attach_until)a

  defp pack(%{inbox: inbox, principal: _} = snapshot) do
    {meta, legacy} = Map.split(snapshot, @metadata)

    {entries, fields} =
      Enum.map_reduce(:queue.to_list(inbox), %{}, fn {message, size}, acc ->
        {extra, old} = Map.split(message, [:hop_count, :_reply])
        {{old, size}, Map.put(acc, message.msg_id, extra)}
      end)

    legacy
    |> Map.put(:inbox, :queue.from_list(entries))
    |> Map.put("rfc2_meta", :erlang.term_to_binary({meta, fields}))
  end

  defp pack(snapshot), do: snapshot

  defp unpack({:ok, %{"rfc2_meta" => bytes} = snapshot}) do
    {meta, fields} = :erlang.binary_to_term(bytes, [:safe])

    entries =
      for {message, size} <- :queue.to_list(snapshot.inbox) do
        {Map.merge(message, Map.get(fields, message.msg_id, %{})), size}
      end

    legacy = Map.delete(snapshot, "rfc2_meta")
    {:ok, Map.merge(%{legacy | inbox: :queue.from_list(entries)}, meta)}
  rescue
    _ -> {:error, :invalid_snapshot}
  end

  defp unpack(result), do: result

  defp matches?(_, nil), do: :ok
  defp matches?(:not_found, _), do: :ok
  defp matches?({:ok, %{journal_id: id, revision: rev}}, {id, rev}), do: :ok
  defp matches?(_, _), do: {:error, :stale_revision}

  # Writers submit the revision they read. Only a successful commit advances it.
  defp advance(:not_found, snapshot), do: advance({:ok, %{}}, snapshot)
  defp advance({:error, _} = error, _), do: error

  defp advance({:ok, saved}, snapshot) do
    epoch = Map.get(snapshot, :session_epoch, 0)
    revision = Map.get(snapshot, :revision, 0)

    cond do
      not is_integer(epoch) or epoch < Map.get(saved, :session_epoch, 0) ->
        {:error, :stale_epoch}

      saved[:journal_id] != nil and snapshot[:journal_id] != saved.journal_id ->
        {:error, :stale_revision}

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
