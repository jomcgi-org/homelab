defmodule Mesh.Store.Route do
  @moduledoc """
  Durable route grants, permanent retirements and deny records. A route
  tombstone commits together with the retirement and removal of its grant. A
  rebound alias is the one exception to a retirement: its grant commits together
  with the removal of the retirement that it supersedes.

  The kind and the tenant of a route never change, also after its retirement. A
  retirement from before kinds existed is ephemeral.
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

  @doc """
  Store an ephemeral word route only if no live word route for the same shard
  already matches `match_fields`. Runs under the store lock so concurrent
  launches across replicas cannot mint duplicate word IDs for one actor.
  """
  @spec put_word_if_absent(map(), [atom()], keyword()) ::
          :ok | {:existing, map()} | {:error, term()}
  def put_word_if_absent(route, match_fields, opts \\ []),
    do: call(opts, {:put_word_if_absent, route, match_fields})

  @spec delete_route(String.t(), keyword()) :: :ok | {:error, term()}
  def delete_route(id, opts \\ []), do: call(opts, {:delete, id})

  @spec retire_route(String.t(), keyword()) :: :ok | {:error, term()}
  def retire_route(id, opts \\ []), do: call(opts, {:retire, id})

  @doc """
  Store a deny. `:expected_owner_uid` and `:expected_rebind_generation` name the
  binding that the caller means to retire. The check runs under the store lock,
  so a late retirement cannot end the binding of the next owner.
  """
  @spec put_tombstone(term(), map(), keyword()) :: :ok | {:error, term()}
  def put_tombstone(key, deny, opts \\ []) do
    case Map.new(Keyword.take(opts, [:expected_owner_uid, :expected_rebind_generation])) do
      expected when expected == %{} -> call(opts, {:deny, key, deny})
      expected -> call(opts, {:deny, key, deny, expected})
    end
  end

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

  def handle_call({:put_word_if_absent, route, match_fields}, _, {:disk, path} = state) do
    result =
      Snapshot.locked(path, fn ->
        with {:ok, journal} <- read_journal(path) do
          case existing_word_route(journal, route, match_fields) do
            %{} = existing ->
              {:existing, existing}

            nil ->
              with :ok <- check(journal, {:put, route}) do
                Snapshot.write(path, change(journal, settle(journal, {:put, route})))
              end
          end
        end
      end)

    {:reply, result, state}
  end

  def handle_call(op, _, {:disk, path} = state) do
    result =
      Snapshot.locked(path, fn ->
        with {:ok, journal} <- read_journal(path),
             :ok <- check(journal, op) do
          Snapshot.write(path, change(journal, settle(journal, op)))
        end
      end)

    {:reply, result, state}
  end

  def handle_call(:load, _, {:postgres, _, _} = state),
    do: Snapshot.query(state, @select, &decode_rows/1)

  def handle_call({:put_word_if_absent, route, match_fields}, _, {:postgres, _, _} = state) do
    query = """
    BEGIN;
    LOCK TABLE mesh_durable_routes, mesh_retired_routes, mesh_route_tombstones
      IN SHARE ROW EXCLUSIVE MODE;
    #{@select}
    """

    case Snapshot.query(state, query, &decode_rows/1) do
      {:reply, {:ok, saved}, state} ->
        journal = %{
          routes: Map.new(saved.routes, &{&1.route_id, &1}),
          retired: MapSet.new(saved.retired),
          tombstones: Map.new(saved.tombstones)
        }

        case existing_word_route(journal, route, match_fields) do
          %{} = existing ->
            Snapshot.query(state, "ROLLBACK", fn [] -> {:existing, existing} end)

          nil ->
            case check(journal, {:put, route}) do
              :ok -> Snapshot.query(state, sql(settle(journal, {:put, route})) <> "; COMMIT")
              error -> Snapshot.query(state, "ROLLBACK", fn [] -> error end)
            end
        end

      {:reply, error, {:postgres, _, socket} = state} when not is_nil(socket) ->
        Snapshot.query(state, "ROLLBACK", fn [] -> error end)

      error ->
        error
    end
  rescue
    ArgumentError -> {:reply, {:error, :invalid_route_id}, state}
  end

  def handle_call(op, _, {:postgres, _, _} = state) do
    # Grants and permanent retirements span three tables. Lock them in the
    # same order, then read the relevant rows under READ COMMITTED.
    {id, keys} = selectors(op)
    keys = Enum.map_join(keys, ", ", &"'#{Snapshot.encode(&1)}'")
    query = """
    BEGIN;
    LOCK TABLE mesh_durable_routes, mesh_retired_routes, mesh_route_tombstones
      IN SHARE ROW EXCLUSIVE MODE;
    SELECT 'route', route_id, payload_b64 FROM mesh_durable_routes WHERE route_id = #{id}
    UNION ALL SELECT 'retired', route_id, NULL FROM mesh_retired_routes WHERE route_id = #{id}
    UNION ALL SELECT 'deny', tombstone_key, payload_b64 FROM mesh_route_tombstones
      WHERE tombstone_key IN (#{keys})
    """

    case Snapshot.query(state, query, &decode_rows/1) do
      {:reply, {:ok, saved}, state} ->
        journal = %{
          routes: Map.new(saved.routes, &{&1.route_id, &1}),
          retired: MapSet.new(saved.retired),
          tombstones: Map.new(saved.tombstones)
        }

        case check(journal, op) do
          :ok -> Snapshot.query(state, sql(settle(journal, op)) <> "; COMMIT")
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

  defp selectors({:put, route}) do
    {quote_literal(route.route_id), [{:tenant, route.tenant_id}, {:route, route.route_id}]}
  end

  defp selectors({:deny, key, deny, _}), do: selectors({:deny, key, deny})
  defp selectors({:deny, {:route, id} = key, _}), do: {quote_literal(id), [key]}
  defp selectors({:deny, key, _}), do: {"NULL", [key]}
  defp selectors({_, id}), do: {quote_literal(id), [{:route, id}]}

  defp existing_word_route(journal, route, match_fields) do
    shard = route[:shard]
    tenant_deny = journal.tombstones[{:tenant, route.tenant_id}]

    journal.routes
    |> Map.values()
    |> Enum.sort_by(& &1.route_id)
    |> Enum.find(fn existing ->
      # RouteSync stores an ephemeral grant without its kind.
      not named?(existing) and
        Mesh.Ingress.Hostname.word_route_id?(existing.route_id, shard) and
        not MapSet.member?(journal.retired, existing.route_id) and
        is_nil(journal.tombstones[{:route, existing.route_id}]) and
        (is_nil(tenant_deny) or
           (existing[:revocation_version] || 0) > tenant_deny.revocation_version) and
        Enum.all?(match_fields, &(existing[&1] == route[&1]))
    end)
  end

  defp named?(record), do: record[:route_kind] == :named
  defp generation(record), do: record[:rebind_generation] || 0
  defp epoch(record), do: record[:route_epoch] || 0

  # A retired ID without a record is from before kinds existed.
  defp retirement(journal, id) do
    if MapSet.member?(journal.retired, id), do: journal.tombstones[{:route, id}] || %{}
  end

  # Only a rebind of an alias in its own tenant may replace an owner or a
  # retirement, and it must advance all three fences.
  defp rebinds?(nil, _), do: false

  defp rebinds?(previous, route) do
    named?(previous) and named?(route) and previous[:tenant_id] == route.tenant_id and
      generation(route) > generation(previous) and
      (route[:route_epoch] || 0) > (previous[:route_epoch] || 0) and
      (route[:revocation_version] || 0) > (previous[:revocation_version] || 0)
  end

  defp check(journal, {:put, route}) do
    previous = journal.routes[route.route_id]
    denied = journal.tombstones[{:tenant, route.tenant_id}]
    version = route[:revocation_version] || 0
    epoch = route[:route_epoch] || 0
    retired = MapSet.member?(journal.retired, route.route_id)
    superseded = previous || (retired && journal.tombstones[{:route, route.route_id}]) || nil
    rebind = rebinds?(superseded, route)

    cond do
      not is_integer(epoch) or epoch < 0 or not is_integer(version) or version < 0 ->
        {:error, :invalid_route}

      retired and not rebind ->
        {:error, :route_id_reused}

      denied && denied.revocation_version >= version ->
        {:error, :revoked}

      rebind ->
        :ok

      previous && named?(previous) != named?(route) ->
        {:error, :route_id_reused}

      previous && (previous.tenant_id != route.tenant_id or
                     previous[:owner_actor_uid] != route[:owner_actor_uid]) ->
        {:error, :route_id_reused}

      previous && version < (previous[:revocation_version] || 0) ->
        {:error, :revoked}

      previous && generation(previous) != generation(route) ->
        {:error, :stale_route_epoch}

      previous && previous != route && epoch <= (previous[:route_epoch] || 0) ->
        {:error, :stale_route_epoch}

      true ->
        :ok
    end
  end

  defp check(journal, {:deny, key, deny}), do: check(journal, {:deny, key, deny, %{}})

  defp check(journal, {:deny, key, deny, expected}) do
    previous = journal.tombstones[key]

    {route, retired} =
      case key do
        {:route, id} -> {journal.routes[id], retirement(journal, id)}
        _ -> {nil, nil}
      end

    with :ok <- valid_version(deny),
         :ok <- expected_binding(route, retired, expected),
         :ok <- same_identity(route, deny),
         :ok <- same_identity(retired, deny),
         :ok <- current_generation(route || retired, deny) do
      cond do
        route && (route[:revocation_version] || 0) > deny.revocation_version ->
          {:error, :stale_version}

        retired && raises_fence?(retired, deny) ->
          :ok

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
  end

  defp check(_, _), do: :ok

  defp valid_version(deny) do
    if is_integer(deny[:revocation_version]) and deny.revocation_version >= 0,
      do: :ok,
      else: {:error, :invalid_version}
  end

  defp expected_binding(_, _, expected) when expected == %{}, do: :ok
  defp expected_binding(nil, nil, _), do: :ok

  defp expected_binding(route, retired, expected) do
    owner = expected[:expected_owner_uid]
    generation = expected[:expected_rebind_generation]
    known = route || retired

    cond do
      route && owner && route[:owner_actor_uid] != owner -> {:error, :not_found}
      generation && generation(known) != generation -> {:error, :stale_route_epoch}
      true -> :ok
    end
  end

  # An ephemeral deny may come from a writer that did not know the tenant.
  defp same_identity(nil, _), do: :ok

  defp same_identity(known, deny) do
    same_tenant =
      known[:tenant_id] == deny[:tenant_id] or
        (not named?(known) and (is_nil(known[:tenant_id]) or is_nil(deny[:tenant_id])))

    if named?(known) == named?(deny) and same_tenant,
      do: :ok,
      else: {:error, :route_id_reused}
  end

  # A writer that missed a rebind must not retire the binding of the next owner.
  defp current_generation(nil, _), do: :ok

  defp current_generation(known, deny) do
    if generation(deny) < generation(known), do: {:error, :stale_route_epoch}, else: :ok
  end

  # Two writers can retire an alias at one version, one of them after a rebind
  # that the other never saw. The higher fences must survive a restart.
  defp raises_fence?(retired, deny) do
    named?(retired) and named?(deny) and
      {generation(deny), epoch(deny)} > {generation(retired), epoch(retired)}
  end

  # `check/2` refused a lower generation, so this never raises a stale one. The
  # epoch, the version and the deadline of one alias only go up.
  defp settle(journal, {:deny, key, deny, _}), do: settle(journal, {:deny, key, deny})

  defp settle(journal, {:deny, {:route, id} = key, deny} = op) do
    route = journal.routes[id]
    retired = retirement(journal, id)
    known = route || retired

    cond do
      is_nil(known) ->
        op

      named?(known) ->
        deny = Map.put(deny, :route_epoch, max(epoch(known), epoch(deny)))
        {:deny, key, if(retired, do: join(retired, deny), else: deny)}

      is_nil(deny[:tenant_id]) and known[:tenant_id] != nil ->
        {:deny, key, Map.put(deny, :tenant_id, known.tenant_id)}

      true ->
        op
    end
  end

  defp settle(_, op), do: op

  defp join(retired, deny) do
    Map.merge(deny, %{
      revocation_version: max(retired.revocation_version, deny.revocation_version),
      expires_at_ms: max(retired[:expires_at_ms] || 0, deny[:expires_at_ms] || 0)
    })
  end

  # `check/2` admits a retired ID only for a rebind.
  defp change(journal, {:put, route}) do
    id = route.route_id

    %{
      journal
      | routes: Map.put(journal.routes, id, route),
        retired: MapSet.delete(journal.retired, id),
        tombstones: Map.delete(journal.tombstones, {:route, id})
    }
  end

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
    """ <> supersede(route)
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

  defp supersede(route) do
    if named?(route) do
      """
      ;
      DELETE FROM mesh_retired_routes WHERE route_id = #{quote_literal(route.route_id)};
      DELETE FROM mesh_route_tombstones
        WHERE tombstone_key = '#{Snapshot.encode({:route, route.route_id})}'
      """
    else
      ""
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
