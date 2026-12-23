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
      :postgres -> Snapshot.postgres(opts[:dsn], @schema)
      _ -> {:stop, :unsupported_route_backend}
    end
  end

  defp open_journal(nil), do: {:stop, :missing_data_dir}

  defp open_journal(dir) do
    # Safe decoding on a cold VM needs the route and deny field atoms.
    {:module, Mesh.RouteSync} = Code.ensure_loaded(Mesh.RouteSync)
    File.mkdir_p!(dir)
    path = Path.join(dir, "routes.bin")

    case Snapshot.read(path) do
      :not_found -> {:ok, {:disk, path, %{routes: %{}, retired: MapSet.new(), tombstones: %{}}}}
      {:ok, journal} -> {:ok, {:disk, path, journal}}
      {:error, reason} -> {:stop, reason}
    end
  end

  @impl true
  def format_status(status), do: %{status | state: :redacted}

  @impl true
  def handle_call(:load, _, :runtime_derived), do: {:reply, {:ok, @empty}, :runtime_derived}
  def handle_call(_, _, :runtime_derived), do: {:reply, :ok, :runtime_derived}

  def handle_call(:load, _, {:disk, _, journal} = state) do
    result = %{
      routes: Map.values(journal.routes),
      retired: MapSet.to_list(journal.retired),
      tombstones: Map.to_list(journal.tombstones)
    }

    {:reply, {:ok, result}, state}
  end

  def handle_call(op, _, {:disk, path, journal} = state) do
    next = change(journal, op)

    case Snapshot.write(path, next) do
      :ok -> {:reply, :ok, {:disk, path, next}}
      error -> {:reply, error, state}
    end
  end

  def handle_call(:load, _, {:postgres, _, _} = state),
    do: Snapshot.query(state, @select, &decode_rows/1)

  def handle_call(op, _, {:postgres, _, _} = state) do
    Snapshot.query(state, sql(op))
  rescue
    ArgumentError -> {:reply, {:error, :invalid_route_id}, state}
  end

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
