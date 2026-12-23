defmodule Mesh.Store.Route do
  @moduledoc """
  Durable route grants, permanent retirements and deny records. A route
  tombstone commits together with the retirement and removal of its grant.
  """
  use GenServer
  alias Mesh.Store.Snapshot
  import Mesh.Store.PgWire, only: [quote_literal: 1]

  @schema """
  CREATE TABLE IF NOT EXISTS mesh_durable_routes (
    route_id TEXT PRIMARY KEY, payload_b64 TEXT NOT NULL
  );
  CREATE TABLE IF NOT EXISTS mesh_retired_routes (route_id TEXT PRIMARY KEY);
  CREATE TABLE IF NOT EXISTS mesh_route_tombstones (
    tombstone_key TEXT PRIMARY KEY, payload_b64 TEXT NOT NULL
  )
  """
  @select """
  SELECT 'route', route_id, payload_b64 FROM mesh_durable_routes
  UNION ALL SELECT 'retired', route_id, NULL FROM mesh_retired_routes
  UNION ALL SELECT 'deny', tombstone_key, payload_b64 FROM mesh_route_tombstones
  """
  @empty %{routes: [], retired: [], tombstones: []}
  @type snapshot :: %{
          routes: [map()],
          retired: [String.t()],
          tombstones: [{term(), map()}]
        }

  def child_spec(opts), do: Snapshot.child_spec(__MODULE__, opts)

  def start_link(opts \\ []),
    do: GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))

  @spec put_route(map(), keyword()) :: :ok | {:error, term()}
  def put_route(route, opts \\ []), do: call(opts, {:put, route})

  @spec delete_route(String.t(), keyword()) :: :ok | {:error, term()}
  def delete_route(id, opts \\ []), do: call(opts, {:delete, id})

  @spec retire_route(String.t(), keyword()) :: :ok | {:error, term()}
  def retire_route(id, opts \\ []), do: call(opts, {:retire, id})

  @spec put_tombstone(term(), map(), keyword()) :: :ok | {:error, term()}
  def put_tombstone(key, deny, opts \\ []), do: call(opts, {:deny, key, deny})

  @spec load_all(keyword()) :: {:ok, snapshot()} | {:error, term()}
  def load_all(opts \\ []), do: call(opts, :load)

  defp call(opts, op) do
    server = opts[:route_store] || opts[:server] || opts[:name] || __MODULE__
    GenServer.call(server, op, :infinity)
  end

  @impl true
  def init(opts) do
    case Keyword.get(opts, :backend, :runtime_derived) do
      :runtime_derived -> {:ok, :runtime_derived}
      :disk -> open_journal(opts[:data_dir])
      :postgres -> Snapshot.postgres(opts, @schema)
      _ -> {:stop, :unsupported_route_backend}
    end
  end

  defp open_journal(nil), do: {:stop, :missing_data_dir}

  defp open_journal(dir) do
    # Safe decoding on a cold VM needs the route and deny field atoms.
    {:module, Mesh.RouteSync} = Code.ensure_loaded(Mesh.RouteSync)
    File.mkdir_p!(dir)
    path = Path.join(dir, "routes.bin")

    case read_journal(path) do
      {:ok, _} -> {:ok, {:disk, path}}
      {:error, reason} -> {:stop, reason}
    end
  end

  defp read_journal(path) do
    case Snapshot.read(path) do
      :not_found -> {:ok, %{routes: %{}, retired: MapSet.new(), tombstones: %{}}}
      result -> result
    end
  end

  @impl true
  def format_status(status), do: %{status | state: :redacted}

  @impl true
  def handle_call(:load, _, :runtime_derived), do: {:reply, {:ok, @empty}, :runtime_derived}
  def handle_call(_, _, :runtime_derived), do: {:reply, :ok, :runtime_derived}

  def handle_call(:load, _, {:disk, path} = state) do
    result =
      with {:ok, journal} <- read_journal(path) do
        {:ok,
         %{
           routes: Map.values(journal.routes),
           retired: MapSet.to_list(journal.retired),
           tombstones: Map.to_list(journal.tombstones)
         }}
      end

    {:reply, result, state}
  end

  def handle_call(op, _, {:disk, path} = state) do
    result =
      Snapshot.locked(path, fn ->
        with {:ok, journal} <- read_journal(path),
             :ok <- check(journal, op) do
          Snapshot.write(path, change(journal, op))
        end
      end)

    {:reply, result, state}
  end

  def handle_call(:load, _, {:postgres, _, _} = state),
    do: Snapshot.query(state, @select, &decode_rows/1)

  def handle_call(op, _, {:postgres, _, _} = state) do
    # Grants and permanent retirements span three tables. Lock them in the
    # same order, then read the relevant rows under READ COMMITTED.
    write = sql(op)
    {id, key} = selectors(op)
    query = """
    BEGIN;
    LOCK TABLE mesh_durable_routes, mesh_retired_routes, mesh_route_tombstones
      IN SHARE ROW EXCLUSIVE MODE;
    SELECT 'route', route_id, payload_b64 FROM mesh_durable_routes WHERE route_id = #{id}
    UNION ALL SELECT 'retired', route_id, NULL FROM mesh_retired_routes WHERE route_id = #{id}
    UNION ALL SELECT 'deny', tombstone_key, payload_b64 FROM mesh_route_tombstones
      WHERE tombstone_key = '#{Snapshot.encode(key)}'
    """

    case Snapshot.query(state, query, &decode_rows/1) do
      {:reply, {:ok, saved}, state} ->
        journal = %{
          routes: Map.new(saved.routes, &{&1.route_id, &1}),
          retired: MapSet.new(saved.retired),
          tombstones: Map.new(saved.tombstones)
        }

        case check(journal, op) do
          :ok -> Snapshot.query(state, write <> "; COMMIT")
          error -> Snapshot.query(state, "ROLLBACK", fn [] -> error end)
        end

      {:reply, error, {:postgres, _, socket} = state} when not is_nil(socket) ->
        Snapshot.query(state, "ROLLBACK", fn [] -> error end)

      error ->
        error
    end
  rescue
    ArgumentError -> {:reply, {:error, :invalid_route_id}, state}
  end

  defp selectors({:put, route}), do: {quote_literal(route.route_id), {:tenant, route.tenant_id}}
  defp selectors({:deny, {:route, id} = key, _}), do: {quote_literal(id), key}
  defp selectors({:deny, key, _}), do: {"NULL", key}
  defp selectors({_, id}), do: {quote_literal(id), {:route, id}}

  defp check(journal, {:put, route}) do
    previous = journal.routes[route.route_id]
    denied = journal.tombstones[{:tenant, route.tenant_id}]
    version = route[:revocation_version] || 0
    epoch = route[:route_epoch] || 0

    cond do
      not is_integer(epoch) or epoch < 0 or not is_integer(version) or version < 0 ->
        {:error, :invalid_route}

      MapSet.member?(journal.retired, route.route_id) ->
        {:error, :route_id_reused}

      denied && denied.revocation_version >= version ->
        {:error, :revoked}

      previous && (previous.tenant_id != route.tenant_id or
                     previous[:owner_actor_uid] != route[:owner_actor_uid]) ->
        {:error, :route_id_reused}

      previous && version < (previous[:revocation_version] || 0) ->
        {:error, :revoked}

      previous && previous != route && epoch <= (previous[:route_epoch] || 0) ->
        {:error, :stale_route_epoch}

      true ->
        :ok
    end
  end

  defp check(journal, {:deny, key, deny}) do
    previous = journal.tombstones[key]
    route = case key do
      {:route, id} -> journal.routes[id]
      _ -> nil
    end

    cond do
      not is_integer(deny[:revocation_version]) or deny.revocation_version < 0 ->
        {:error, :invalid_version}

      route && (route[:revocation_version] || 0) > deny.revocation_version ->
        {:error, :stale_version}

      route && deny[:tenant_id] && route.tenant_id != deny.tenant_id ->
        {:error, :route_id_reused}

      previous && previous != deny &&
          ((match?({:principal, _, _}, key) and previous[:expires_at_ms] > deny[:expires_at_ms]) or
             previous.revocation_version > deny.revocation_version or
             (previous.revocation_version == deny.revocation_version and
                previous[:expires_at_ms] >= deny[:expires_at_ms])) ->
        {:error, :stale_version}

      true ->
        :ok
    end
  end

  defp check(_, _), do: :ok

  defp change(journal, {:put, route}), do: put_in(journal.routes[route.route_id], route)
  defp change(journal, {:delete, id}), do: update_in(journal.routes, &Map.delete(&1, id))

  defp change(journal, {:retire, id}) do
    journal = change(journal, {:delete, id})
    update_in(journal.retired, &MapSet.put(&1, id))
  end

  defp change(journal, {:deny, key, deny}) do
    journal = put_in(journal.tombstones[key], deny)

    case key do
      {:route, id} -> change(journal, {:retire, id})
      _ -> journal
    end
  end

  defp sql({:put, route}) do
    """
    INSERT INTO mesh_durable_routes VALUES
      (#{quote_literal(route.route_id)}, '#{Snapshot.encode(route)}')
    ON CONFLICT (route_id) DO UPDATE SET payload_b64 = EXCLUDED.payload_b64
    """
  end

  defp sql({:delete, id}),
    do: "DELETE FROM mesh_durable_routes WHERE route_id = #{quote_literal(id)}"

  defp sql({:retire, id}) do
    """
    INSERT INTO mesh_retired_routes VALUES (#{quote_literal(id)}) ON CONFLICT DO NOTHING;
    #{sql({:delete, id})}
    """
  end

  defp sql({:deny, key, deny}) do
    # PostgreSQL runs a single simple-query message in one implicit transaction.
    upsert = """
    INSERT INTO mesh_route_tombstones VALUES
      ('#{Snapshot.encode(key)}', '#{Snapshot.encode(deny)}')
    ON CONFLICT (tombstone_key) DO UPDATE SET payload_b64 = EXCLUDED.payload_b64
    """

    case key do
      {:route, id} -> upsert <> ";" <> sql({:retire, id})
      _ -> upsert
    end
  end

  defp decode_rows(rows) do
    Enum.reduce_while(rows, {:ok, @empty}, fn row, {:ok, acc} ->
      case decode_row(row, acc) do
        {:ok, next} -> {:cont, {:ok, next}}
        error -> {:halt, error}
      end
    end)
  end

  defp decode_row(["retired", id, nil], acc), do: {:ok, %{acc | retired: [id | acc.retired]}}

  defp decode_row(["route", _, payload], acc) do
    with {:ok, route} <- Snapshot.decode64(payload),
         do: {:ok, %{acc | routes: [route | acc.routes]}}
  end

  defp decode_row(["deny", encoded, payload], acc) do
    with {:ok, key} <- Snapshot.decode64(encoded),
         {:ok, deny} <- Snapshot.decode64(payload),
         do: {:ok, %{acc | tombstones: [{key, deny} | acc.tombstones]}}
  end
end
