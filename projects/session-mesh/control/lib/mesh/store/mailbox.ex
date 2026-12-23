defmodule Mesh.Store.Snapshot do
  @moduledoc false
  alias Mesh.Store.PgWire

  # One writer per journal. A failed write never replaces the last snapshot.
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

  def postgres(dsn, schema) do
    with {:ok, socket} <- PgWire.connect(dsn),
         {:ok, []} <- PgWire.query(socket, schema) do
      {:ok, {:postgres, dsn, socket}}
    else
      {:error, reason} -> {:stop, reason}
    end
  end

  # Discard a failed connection. Do not retry an ambiguous write.
  def query(state, sql, parse \\ fn [] -> :ok end)

  def query({:postgres, dsn, nil} = state, sql, parse) do
    case PgWire.connect(dsn) do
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
        Snapshot.postgres(opts[:dsn], @schema)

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
        {:save, snapshot} -> Snapshot.write(path, snapshot)
        :load -> Snapshot.read(path)
        :delete -> remove(path)
      end

    {:reply, result, state}
  end

  def handle_call({{tenant, uid}, op}, _, {:postgres, _, _} = state) do
    tenant = quote_literal(tenant)
    uid = quote_literal(uid)
    where = "WHERE tenant_id = #{tenant} AND actor_uid = #{uid}"

    case op do
      {:save, snapshot} ->
        sql = """
        INSERT INTO mesh_mailboxes VALUES
          (#{tenant}, #{uid}, '#{Snapshot.encode(snapshot)}', #{System.system_time(:millisecond)})
        ON CONFLICT (tenant_id, actor_uid) DO UPDATE
          SET payload_b64 = EXCLUDED.payload_b64, updated_at_ms = EXCLUDED.updated_at_ms
        """

        Snapshot.query(state, sql)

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

  defp missing(:error), do: :not_found
  defp missing(found), do: found

  defp remove(path) do
    case File.rm(path) do
      {:error, :enoent} -> :ok
      result -> result
    end
  end
end
