defmodule Mesh.RouteSync do
  @moduledoc """
  Route ownership is independent of sessions. One writer serializes grants,
  retirement and peer snapshots. Request handlers read protected ETS directly.

  A route epoch fences owners. The revocation clock fences grants. A route ID
  stays retired after its short-lived deny record expires.

  Set :expected_peers (or :cluster_peers) to the cluster's stable node names
  to require contact after restart. Local replicas can use :node_incarnation
  IDs. Update this list for future starts when retiring a writer.
  """
  use GenServer

  alias Mesh.Ingress.Hostname
  alias Mesh.Store.Route
  @group {__MODULE__, :owners}
  # A key in the vector of a pull. It tells that the sender keeps :gaps and can
  # take an incremental answer. Owners are strings, and the previous release
  # reads only its own owner from the vector, so it ignores this key.
  @incremental {__MODULE__, :incremental}
  @max_background_refreshes 16
  @max_refresh_queue 4_096
  @defaults %{
    owner_actor_id: nil,
    owner_actor_uid: nil,
    owner_zone: nil,
    activation_id: nil,
    runtime_ref: nil,
    upstream_url: nil,
    endpoint_name: nil,
    endpoint_verified_at_ms: nil,
    route_epoch: 1,
    revocation_version: 0,
    allow_principals: nil,
    allow_groups: nil,
    allow_zones: nil,
    allow_iframe_embed: false,
    frame_ancestors: [],
    interstitial_enabled: true,
    parked: false
  }

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  defp server(opts),
    do:
      opts[:route_sync] || opts[:server] ||
        if(opts[:config], do: __MODULE__, else: opts[:name] || __MODULE__)

  defp table(opts), do: opts[:route_table] || opts[:table] || :mesh_route_sync
  defp now, do: System.system_time(:millisecond)
  defp monotonic, do: System.monotonic_time(:millisecond)
  defp get(table, key), do: :ets.lookup_element(table, key, 2, nil)

  @spec put_route(map(), keyword()) :: {:ok, map()} | {:error, atom()}
  def put_route(route, opts \\ []) do
    GenServer.call(server(opts), {:put, route, opts[:revocation_version]})
  end

  def delete_route(id, opts \\ []), do: GenServer.call(server(opts), {:delete, id})

  @spec lookup_route(String.t(), keyword()) :: {:ok, map()} | {:error, :not_found | :revoked}
  def lookup_route(id, opts \\ []) when is_binary(id) do
    table = table(opts)
    %{denies: denies, retired: retired} = get(table, :tables)
    route = get(table, id)
    previous = route || get(table, {:expired, id})
    tenant = opts[:tenant_id] || (previous && previous.tenant_id)

    cond do
      previous && previous.tenant_id != tenant -> {:error, :not_found}
      denied?(denies, tenant, id, nil, route) -> {:error, :revoked}
      :ets.member(retired, id) -> {:error, :not_found}
      route -> {:ok, route}
      opts[:runtime_fallback] && tenant -> from_runtime(tenant, id, opts)
      true -> {:error, :not_found}
    end
  rescue
    ArgumentError -> {:error, :not_found}
  end

  defp from_runtime(tenant, id, opts) do
    {adapter, runtime_opts} =
      Mesh.Runtime.adapter(Keyword.put_new_lazy(opts, :config, &Mesh.Config.default/0))

    with {:ok, %{tenant_id: ^tenant} = result} <- adapter.lookup_route(tenant, id, runtime_opts),
         ^id <- Map.get(result, :route_id, id) do
      route =
        result
        |> runtime_audience()
        |> Map.take(
          Map.keys(@defaults) ++ [:shard, :tenant_id, :hostname, :upstream_protocol, :http2]
        )
        |> Map.put(:route_id, id)
        |> Map.put_new(:shard, opts[:shard])
        |> Map.put_new(:owner_actor_uid, Map.get(result, :actor_uid))
        |> Map.put_new(:owner_zone, Map.get(result, :zone))
        |> Map.put_new(:upstream_url, Map.get(result, :endpoint))

      with {:ok, route} <- resolve_runtime_route(route, adapter, runtime_opts) do
        # A revoke or a newer grant may have won the race with the runtime.
        put_route(route, opts)
        lookup_route(id, Keyword.delete(opts, :runtime_fallback))
      end
    else
      _ -> {:error, :not_found}
    end
  catch
    :exit, _ -> {:error, :not_found}
  end

  # Proto3 repeated fields cannot distinguish an absent list from an empty
  # one. Only the wire response has that convention. Keep [] on local grants.
  defp runtime_audience(%Mesh.V1.LookupRouteResponse{} = result) do
    Enum.reduce([:allow_principals, :allow_groups], result, fn key, acc ->
      if Map.fetch!(acc, key) == [], do: Map.put(acc, key, nil), else: acc
    end)
  end

  defp runtime_audience(result), do: result

  defp resolve_runtime_route(%{upstream_url: endpoint} = route, adapter, opts) do
    cond do
      http_url?(endpoint) ->
        # LookupRoute authorizes the Service and port. ResolveEndpoint checks
        # only the binding here, even when an older runtime returns a Pod URL.
        route = Map.merge(route, %{service_url: endpoint, endpoint_name: nil})
        resolve(route, adapter, opts, route[:activation_id])

      is_binary(endpoint) and Regex.match?(~r/\A[A-Za-z0-9_.-]+\z/, endpoint) ->
        resolve(Map.put(route, :endpoint_name, endpoint), adapter, opts, route[:activation_id])

      true ->
        {:error, :not_found}
    end
  end

  @doc false
  def http_url?(url) when is_binary(url) do
    with {:ok, uri} <- URI.new(url) do
      uri.scheme in ["http", "https"] and is_binary(uri.host) and uri.host != "" and
        uri.port in 1..65_535 and is_nil(uri.userinfo) and is_nil(uri.fragment) and is_nil(uri.query)
    else
      _ -> false
    end
  end

  def http_url?(_), do: false

  defp resolve(route, adapter, opts, expected) do
    tenant = route.tenant_id
    uid = route.owner_actor_uid
    opts = Keyword.merge(opts, activation_id: expected, endpoint_name: route[:endpoint_name])
    started = now()

    with true <- is_binary(uid) and uid != "",
         {:ok,
          %{runtime_binding: %{actor_uid: ^uid, activation_id: id} = binding} = response} <-
           adapter.resolve_endpoint(tenant, uid, opts),
         true <- Map.get(response, :tenant_id, tenant) == tenant,
         true <- Map.get(binding, :tenant_id, tenant) == tenant,
         true <- is_nil(expected) or id == expected,
         parked when is_boolean(parked) <- Map.get(response, :parked),
         true <- is_binary(id) and String.trim(id) != "",
         url = route[:service_url] || Map.get(response, :upstream_uri),
         true <- http_url?(url) or (parked and url in [nil, ""]) do
      {:ok,
       Map.merge(route, %{
         activation_id: id,
         runtime_ref: Map.get(binding, :runtime_ref),
         upstream_url: unless(parked, do: url),
         parked: parked,
         endpoint_verified_at_ms: started
       })}
    else
      _ -> {:error, :not_found}
    end
  end

  @doc "Recheck runtime bindings before a new handoff. Static grants have no selector or timestamp."
  def ensure_endpoint(route, opts) do
    if endpoint_current?(route, opts) do
      {:ok, route}
    else
      verified = route[:endpoint_verified_at_ms]
      {adapter, runtime_opts} = Mesh.Runtime.adapter(opts)
      # Pin the first selector lookup to its publisher. Later refreshes
      # ask for the current incarnation so replacement is observable.
      expected = if is_nil(verified) and is_nil(route[:service_url]), do: route.activation_id

      case resolve(route, adapter, runtime_opts, expected) do
        {:ok, resolved} ->
          GenServer.call(server(opts), {:refresh, route, resolved})

        {:error, _} = error ->
          if verified || route.upstream_url,
            do: GenServer.call(server(opts), {:invalidate_endpoint, route})
          error
      end
    end
  end

  @doc "True if `ensure_endpoint/2` returns this route as it is, without a call to the runtime."
  def endpoint_current?(route, opts) do
    {ttl, _swr} = endpoint_windows(opts)

    case route[:endpoint_verified_at_ms] do
      nil -> is_nil(route[:endpoint_name]) and is_nil(route[:service_url])
      verified -> (now() - verified) in 0..(ttl - 1)//1
    end
  end

  @doc """
  True when an already-verified, non-parked route is inside its opt-in
  stale-while-revalidate window and may be served while refreshing asynchronously.
  """
  def endpoint_stale_revalidatable?(route, opts) do
    {ttl, swr} = endpoint_windows(opts)
    verified = route[:endpoint_verified_at_ms]

    ttl > 0 and swr > 0 and route[:parked] == false and http_url?(route[:upstream_url]) and
      is_integer(verified) and verified > 0 and
      (now() - verified) in ttl..(ttl + swr - 1)//1
  end

  @doc "Trigger a coalesced background endpoint refresh bounded below revocation_bound_ms."
  def refresh_endpoint_async(route, opts) do
    {ttl, swr} = endpoint_windows(opts)
    cluster = if opts[:config], do: opts[:config].cluster, else: %{}
    bound = opts[:revocation_bound_ms] || Map.get(cluster, :revocation_bound_ms, 30_000)
    timeout = refresh_timeout(bound, ttl, swr, opts[:refresh_timeout_ms])
    adapter = Mesh.Runtime.adapter(opts)
    GenServer.cast(server(opts), {:refresh_endpoint_async, route, adapter, timeout, ttl})
  end

  defp endpoint_windows(opts) do
    ingress = if opts[:config], do: opts[:config].wedges.ingress, else: %{}
    ttl = Keyword.get(opts, :endpoint_ttl_ms, Map.get(ingress, :endpoint_ttl_ms, 5_000))

    swr =
      Keyword.get(
        opts,
        :endpoint_stale_while_revalidate_ms,
        Map.get(ingress, :endpoint_stale_while_revalidate_ms, 0)
      )

    {if(is_integer(ttl) and ttl >= 0, do: ttl, else: 5_000),
     if(is_integer(swr) and swr > 0, do: swr, else: 0)}
  end

  defp refresh_timeout(bound, ttl, swr, explicit) do
    budget = max(bound - (ttl + swr), 1_000)
    min(explicit || 5_000, budget)
  end

  def same_grant?(left, right) do
    grant(left) == grant(right)
  end

  # A grant from before :runtime_ref existed names no runtime target.
  defp grant(route),
    do: route |> Map.delete(:endpoint_verified_at_ms) |> Map.put_new(:runtime_ref, nil)

  @doc "Verify the wake binding and replace only the parked grant that initiated it."
  def refresh_wake(route, response, opts) do
    uid = route.owner_actor_uid
    tenant = route.tenant_id
    {adapter, runtime_opts} = Mesh.Runtime.adapter(opts)

    with %{runtime_binding: %{actor_uid: ^uid, activation_id: id} = binding} <- response,
         true <- is_binary(id) and String.trim(id) != "" and id != route.activation_id,
         true <- Map.get(response, :tenant_id, tenant) == tenant,
         true <- Map.get(binding, :tenant_id, tenant) == tenant,
         {:ok, %{parked: false} = resolved} <- resolve(route, adapter, runtime_opts, id) do
      GenServer.call(server(opts), {:refresh, route, resolved})
    else
      _ -> {:error, :invalid_wake}
    end
  end

  def revoke_route(tenant, id, opts \\ []), do: revoke(:route, tenant, id, opts)
  def kill_tenant(tenant, opts \\ []), do: revoke(:tenant, tenant, nil, opts)
  def revoke_principal(tenant, uid, opts \\ []), do: revoke(:principal, tenant, uid, opts)

  defp revoke(kind, tenant, subject, opts) do
    GenServer.call(server(opts), {:deny, kind, tenant, subject, opts[:credential_expires_at_ms]})
  end

  def revoked?(tenant, id, uid, opts \\ []) do
    table = table(opts)
    %{denies: denies} = get(table, :tables)
    denied?(denies, tenant, id, uid, get(table, id))
  rescue
    ArgumentError -> true
  end

  defp denied?(denies, tenant, id, uid, route) do
    route_denied =
      case get(denies, {:route, id}) do
        %{tenant_id: owner, expires_at_ms: expiry} when owner == tenant or is_nil(tenant) ->
          expiry > now()

        _ ->
          false
      end

    killed = get(denies, {:tenant, tenant})
    principal = get(denies, {:principal, tenant, uid})

    route_denied or
      (killed != nil and
         (route == nil or route.tenant_id != tenant or
            killed.revocation_version >= route.revocation_version)) or
      (principal != nil and principal.expires_at_ms > now())
  end

  def subscribe(pid \\ self(), opts \\ []), do: GenServer.call(server(opts), {:subscribe, pid})

  def list_routes(opts \\ []) do
    table = table(opts)
    %{denies: denies} = get(table, :tables)

    for {id, route} when is_binary(id) <- :ets.tab2list(table),
        not denied?(denies, route.tenant_id, id, nil, route) do
      route
    end
    |> Enum.sort_by(& &1.route_id)
  rescue
    ArgumentError -> []
  end

  @doc "Return the last confirmed authority contact in local monotonic milliseconds."
  def authority_time(opts \\ []) do
    GenServer.call(server(opts), :authority_time)
  end

  def version_vector(opts \\ []), do: get(table(opts), :vector)

  def snapshot_chunks(opts \\ []),
    do: Enum.chunk_every(list_routes(opts), opts[:chunk_size] || 256)

  def merge_remote_snapshot(owner, seq, routes, tombstones, opts \\ []) do
    GenServer.call(server(opts), {:merge, owner, seq, routes, tombstones})
  end

  def expire_down_owner(owner, opts \\ []), do: GenServer.call(server(opts), {:down, owner})

  @doc """
  Retire a connected writer by PID, node or incarnation after draining its grants.
  The writer must fence itself and send its final denies. A lost connection
  alone never reduces the set of authorities required for renewal.
  """
  def retire_peer(peer_id, opts \\ []) do
    with {:ok, writer} <- GenServer.call(server(opts), {:writer, peer_id}) do
      GenServer.call(writer, :retire)
    end
  catch
    :exit, _ -> {:error, :unavailable}
  end

  def drain_routes(target, opts \\ []) do
    owner = get(table(opts), :owner)

    remote =
      opts[:remote_opts] || Keyword.take(opts, [:route_sync, :server, :route_table, :table])

    routes = Enum.filter(list_routes(opts), &(&1.owner_incarnation == owner))

    count = Enum.count(routes, &handoff(&1, target, remote, opts))
    {:ok, count}
  end

  defp handoff(route, target, remote, opts) do
    grant = %{route | route_epoch: route.route_epoch + 1}

    with {:ok, adopted} <-
           :erpc.call(target, __MODULE__, :put_route, [grant, remote], opts[:timeout_ms] || 5_000) do
      :ok = merge_remote_snapshot(adopted.owner_incarnation, adopted.seq, [adopted], [], opts)
      true
    else
      _ -> false
    end
  catch
    :error, {:erpc, _} -> false
    :error, {:exception, _, _} -> false
    :exit, _ -> false
  end

  def record_idp_lag(ms, opts \\ []) when is_integer(ms) and ms >= 0,
    do: GenServer.call(server(opts), {:lag, ms})

  def idp_lag_ms(opts \\ []), do: get(table(opts), :lag)

  @impl true
  def init(opts) do
    table = :ets.new(table(opts), [:named_table, :protected, read_concurrency: true])
    denies = :ets.new(:denies, [:protected, read_concurrency: true])
    retired = :ets.new(:retired, [:protected, read_concurrency: true])
    owner = opts[:node_incarnation] || Hostname.mint_route_id()
    ttl = opts[:lease_ttl_ms] || 20_000
    vector = %{owners: %{owner => 0}, tombstone_version: 0}

    # Seed the authority set before discovery. A restart during a partition
    # must not grant a fresh lease until every configured writer has replied.
    contacts =
      (opts[:expected_peers] || opts[:cluster_peers] || configured_peers())
      |> Enum.map(&peer_key/1)
      |> Map.new(&{&1, nil})
      |> Map.drop([self(), owner, peer_key(node())])

    started = System.monotonic_time(:millisecond)

    :ets.insert(table,
      tables: %{denies: denies, retired: retired},
      owner: owner,
      vector: vector,
      lag: 0
    )

    timer = Process.send_after(self(), :sync_authority, max(div(ttl, 4), 1))
    {endpoint_ttl_ms, swr_ms} = endpoint_windows(opts)
    cluster = if opts[:config], do: opts[:config].cluster, else: %{}
    revocation_bound_ms = opts[:revocation_bound_ms] || Map.get(cluster, :revocation_bound_ms, 30_000)

    runtime_adapter =
      if endpoint_ttl_ms > 0 and swr_ms > 0 and (opts[:runtime] || opts[:config]) do
        Mesh.Runtime.adapter(opts)
      end

    state = %{
      store: route_store(opts),
      shared_store: match?(%{adapters: %{route_store: %{backend: :postgres}}}, opts[:config]),
      clustered: contacts != %{} or Keyword.get(opts, :clustered, Node.alive?()),
      fresh_at: if(contacts == %{}, do: started, else: started - ttl),
      peer_contacts: contacts,
      retired_writers: MapSet.new(),
      retiring: false,
      pulls: %{},
      sync_timer: timer,
      table: table,
      denies: denies,
      retired: retired,
      domain: opts[:sandbox_domain] || "mesh.localhost",
      ttl: ttl,
      endpoint_ttl_ms: endpoint_ttl_ms,
      swr_ms: swr_ms,
      runtime_adapter: runtime_adapter,
      refresh_timeout_ms: refresh_timeout(revocation_bound_ms, endpoint_ttl_ms, swr_ms, opts[:refresh_timeout_ms]),
      refreshing: %{},
      refresh_refs: %{},
      refresh_queue: :queue.new(),
      refresh_queued: MapSet.new(),
      retention: ttl + (opts[:max_partition_ms] || 60_000),
      credential_ttl: opts[:max_credential_ttl_ms] || 86_400_000,
      owner: owner,
      vector: vector,
      subscribers: %{},
      peers: %{},
      # Peer PID => stamp of the last answer that it got while it was a member.
      answered: %{},
      # Owner => time when its vector may have passed grants that never arrived.
      gaps: %{},
      down: %{},
      incomplete: MapSet.new(),
      failed_owners: MapSet.new(),
      changed_owners: MapSet.new(),
      pending_denies: %{},
      pg_ref: nil,
      pg: opts[:pg] || :mesh_pg
    }

    case restore(state) do
      {:ok, state} -> connect_peers(state, state.pg)
      {:error, reason} -> {:stop, reason}
    end
  end

  defp connect_peers(state, pg) do
    if Process.whereis(pg) do
      {ref, members} = :pg.monitor(pg, @group)
      :ok = :pg.join(pg, @group, self())
      {:ok, join(%{state | pg_ref: ref}, members)}
    else
      {:ok, state}
    end
  end

  defp route_store(opts) do
    case opts[:config] do
      %{adapters: %{route_store: %{backend: :runtime_derived}}} -> nil
      _ -> opts[:route_store]
    end
  end

  defp restore(%{store: nil} = state), do: {:ok, state}

  defp restore(state) do
    with {:ok, saved} <- Route.load_all(server: state.store) do
      # Restore denies first, including the version of expired records. Never
      # advertise a recovered grant before checking its retirement fence.
      replay = %{state | store: nil}

      version =
        Enum.reduce(saved.tombstones, 0, fn {_key, deny}, version ->
          install_deny(replay, deny)
          max(version, deny.revocation_version)
        end)

      for id <- saved.retired do
        retired = %{
          kind: :route,
          route_id: id,
          tenant_id: nil,
          revocation_version: 0,
          expires_at_ms: 0,
          deleted: true
        }

        :ets.insert_new(state.retired, {id, retired, stamp()})
      end

      {seq, version} =
        Enum.reduce(saved.routes, {0, version}, fn route, {seq, version} ->
          route = Map.merge(@defaults, grant(route))
          version = max(version, route.revocation_version)

          cond do
            :ets.member(state.retired, route.route_id) ->
              {seq, version}

            denied?(state.denies, route.tenant_id, route.route_id, nil, route) ->
              # Keep the tenant and epoch fence without trying to republish a killed grant.
              expire_route(state, route)
              {seq, version}

            route.owner_node != Atom.to_string(node()) ->
              # A restart cannot renew a remote lease. Keep its identity and
              # epoch until the peer supplies a fresh snapshot.
              expire_route(state, route)
              {seq, version}

            true ->
              # A new incarnation must include recovered routes in peer pulls.
              recovered = %{
                route
                | owner_incarnation: state.owner,
                  owner_node: node(),
                  route_epoch: route.route_epoch + 1,
                  seq: seq + 1
              }

              # Persist the new fence before making it visible to any reader.
              case store_route(state, recovered) do
                :ok ->
                  {seq + 1, version}

                {:error, _} ->
                  # Another writer can win between load_all and recovery.
                  expire_route(state, route)
                  {seq, version}
              end
          end
        end)

      {:ok, publish(state, state.owner, seq, version)}
    end
  end

  @impl true
  def handle_call({:writer, id}, _, state) do
    writer =
      Enum.find_value([{self(), state.owner} | Map.to_list(state.peers)], fn {peer, owner} ->
        if id == peer or (owner != nil and id == owner) or
             id in [node(peer), Atom.to_string(node(peer))],
          do: peer
      end)

    {:reply, if(writer, do: {:ok, writer}, else: {:error, :unknown_peer}), state}
  end

  def handle_call(:retire, _, state) do
    # Messages from this process arrive in order, including a revoke issued
    # immediately before retirement. Fence the incarnation even after leave.
    broadcast(state, {:delta, state.owner, state.vector.owners[state.owner], [], denies(state)})
    broadcast(state, {:mesh_peer_retired, {self(), state.owner}})
    if state.pg_ref, do: :pg.leave(state.pg, @group, self())
    for route <- list_routes(table: state.table), do: expire_route(state, route)
    {:reply, :ok, advance(%{state | retiring: true})}
  end

  def handle_call(:authority_time, _, %{retiring: true} = state),
    do: {:reply, System.monotonic_time(:millisecond) - state.ttl, state}

  def handle_call(_, _, %{retiring: true} = state), do: {:reply, {:error, :retired}, state}

  def handle_call(:authority_time, _, state) do
    state =
      if not state.clustered and not state.shared_store and is_nil(state.store),
        do: %{state | fresh_at: System.monotonic_time(:millisecond)},
        else: state

    {:reply, state.fresh_at, state}
  end

  def handle_call({:invalidate_endpoint, previous}, _, state) do
    {reply, state} = apply_invalidate_endpoint(previous, state)
    {:reply, reply, state}
  end

  def handle_call({:refresh, previous, resolved}, _, state) do
    {reply, state} = apply_refresh(previous, resolved, state)
    {:reply, reply, state}
  end

  def handle_call({:subscribe, pid}, _, state) do
    subscribers = Map.put_new_lazy(state.subscribers, pid, fn -> Process.monitor(pid) end)
    {:reply, :ok, %{state | subscribers: subscribers}}
  end

  def handle_call({:lag, lag}, _, state) do
    :ets.insert(state.table, {:lag, lag})
    {:reply, :ok, state}
  end

  def handle_call({:put, route, version}, _, state) do
    {reply, state} = put_route_state(route, version, state)
    {:reply, reply, state}
  end

  def handle_call({:delete, id}, _, state) do
    route = get(state.table, id)
    tenant = route && route.tenant_id
    local_deny(state, :route, tenant, id, nil, true)
  end

  def handle_call({:deny, kind, tenant, subject, expiry}, _, state) do
    local_deny(state, kind, tenant, subject, expiry, false)
  end

  def handle_call({:merge, owner, seq, routes, tombstones}, _, state) do
    state =
      if seq >= Map.get(state.vector.owners, owner, -1) do
        %{state | down: Map.delete(state.down, owner)}
      else
        state
      end

    # This call can overtake the owner's own deltas. Ask that owner for all of
    # its grants once more, because a filtered answer would skip those.
    state =
      if owner != state.owner and not MapSet.member?(state.retired_writers, owner),
        do: %{state | clustered: true, gaps: Map.put(state.gaps, owner, monotonic())},
        else: state

    {:reply, :ok, merge(state, owner, seq, routes, tombstones)}
  end

  def handle_call({:down, owner}, _, state),
    do: {:reply, :ok, hold(%{state | clustered: true}, owner)}

  @impl true
  def handle_cast(_, %{retiring: true} = state), do: {:noreply, state}

  def handle_cast({:refresh_endpoint_async, route, adapter, timeout, ttl}, state) do
    {:noreply, enqueue_refresh(state, route.route_id, adapter, timeout, ttl)}
  end

  defp apply_invalidate_endpoint(previous, state) do
    current = get(state.table, previous.route_id)

    if current != nil and same_grant?(current, previous) and
         (current.endpoint_verified_at_ms || 0) <= (previous.endpoint_verified_at_ms || 0) and
         current.upstream_url != nil do
      # Keep the selector for a later retry, but cut streams to the old IP.
      invalid = %{current | upstream_url: nil, endpoint_verified_at_ms: 0}
      apply_refresh(current, invalid, state)
    else
      {:ok, state}
    end
  end

  defp apply_refresh(previous, resolved, state) do
    current = get(state.table, previous.route_id)

    cond do
      current && not denied?(state.denies, current.tenant_id, current.route_id, nil, current) &&
          same_grant?(current, resolved) ->
        # Reverification alone must not change ownership, cut live streams
        # or invalidate concurrent single-use handoffs.
        time = max(current.endpoint_verified_at_ms || 0, resolved.endpoint_verified_at_ms)
        updated = %{current | endpoint_verified_at_ms: time}
        :ets.insert(state.table, {updated.route_id, updated})
        {{:ok, updated}, state}

      not is_nil(current) and same_grant?(current, previous) and
          (current == previous or
             (resolved.endpoint_verified_at_ms || 0) >= (current.endpoint_verified_at_ms || 0)) ->
        route = %{resolved | route_epoch: previous.route_epoch + 1}
        put_route_state(route, nil, state)

      not is_nil(current) and current.route_epoch == previous.route_epoch + 1 and
          same_grant?(
            Map.drop(current, [:route_epoch, :owner_incarnation, :owner_node, :seq, :updated_at_ms]),
            Map.drop(resolved, [:route_epoch, :owner_incarnation, :owner_node, :seq, :updated_at_ms])
          ) ->
        {{:ok, current}, state}

      true ->
        {{:error, :stale_route_epoch}, state}
    end
  end

  defp put_route_state(route, version, state) do
    seq = state.vector.owners[state.owner] + 1

    with {:ok, route} <- normalize(route, state),
         route =
           %{route | revocation_version: version || route.revocation_version}
           |> Map.put(:owner_incarnation, state.owner),
         :ok <- admissible(route, state),
         route = Map.merge(route, %{owner_node: node(), seq: seq, updated_at_ms: now()}),
         :ok <- store_route(state, route) do
      state = publish(state, state.owner, seq, route.revocation_version)
      broadcast(state, {:delta, state.owner, seq, [route], []})
      {{:ok, route}, state}
    else
      error -> {error, state}
    end
  end

  defp enqueue_refresh(state, route_id, adapter, timeout, ttl) do
    cond do
      Map.has_key?(state.refreshing, route_id) or MapSet.member?(state.refresh_queued, route_id) ->
        state

      map_size(state.refreshing) < @max_background_refreshes ->
        start_refresh(state, route_id, adapter, timeout, ttl)

      MapSet.size(state.refresh_queued) < @max_refresh_queue ->
        %{
          state
          | refresh_queue: :queue.in({route_id, adapter, timeout, ttl}, state.refresh_queue),
            refresh_queued: MapSet.put(state.refresh_queued, route_id)
        }

      true ->
        state
    end
  end

  defp start_refresh(state, route_id, {adapter, runtime_opts}, timeout, ttl) do
    case get(state.table, route_id) do
      %{parked: false} = route ->
        needs_resolve = not is_nil(route[:endpoint_name]) or not is_nil(route[:service_url])
        verified = route[:endpoint_verified_at_ms]

        fresh =
          is_integer(verified) and verified > 0 and ttl > 0 and
            (now() - verified) in 0..(ttl - 1)//1

        if needs_resolve and not fresh and http_url?(route[:upstream_url]) and
             not denied?(state.denies, route.tenant_id, route.route_id, nil, route) do
          parent = self()
          expected = if is_nil(verified) and is_nil(route[:service_url]), do: route.activation_id

          {pid, ref} =
            spawn_monitor(fn ->
              result =
                try do
                  resolve(route, adapter, Keyword.put(runtime_opts, :timeout, timeout), expected)
                rescue
                  _ -> {:error, :unavailable}
                catch
                  _, _ -> {:error, :unavailable}
                end

              send(parent, {:refresh_result, self(), route, result})
            end)

          %{
            state
            | refreshing: Map.put(state.refreshing, route_id, {ref, pid, route, false}),
              refresh_refs: Map.put(state.refresh_refs, ref, route_id)
          }
        else
          state
        end

      _ ->
        state
    end
  end

  defp drain_refresh_queue(state) do
    if map_size(state.refreshing) >= @max_background_refreshes do
      state
    else
      case :queue.out(state.refresh_queue) do
        {{:value, {route_id, adapter, timeout, ttl}}, rest} ->
          state = %{
            state
            | refresh_queue: rest,
              refresh_queued: MapSet.delete(state.refresh_queued, route_id)
          }

          state = start_refresh(state, route_id, adapter, timeout, ttl)
          drain_refresh_queue(state)

        {:empty, _} ->
          state
      end
    end
  end

  defp normalize(%{route_id: id, shard: shard, tenant_id: tenant} = input, state)
       when is_binary(tenant) and tenant != "" do
    with {:ok, host} <- Hostname.format_host(shard, id, state.domain),
         ^host <- Map.get(input, :hostname, host) do
      {:ok, @defaults |> Map.merge(input) |> Map.put(:hostname, host)}
    else
      _ -> {:error, :invalid_host}
    end
  end

  defp normalize(_, _), do: {:error, :invalid_route}

  defp admissible(route, state) do
    live = get(state.table, route.route_id)
    previous = live || get(state.table, {:expired, route.route_id})
    tenant_deny = get(state.denies, {:tenant, route.tenant_id})

    cond do
      not is_integer(route.route_epoch) or route.route_epoch < 0 or
        not is_integer(route.revocation_version) or route.revocation_version < 0 ->
        {:error, :invalid_route}

      :ets.member(state.retired, route.route_id) ->
        {:error, :route_id_reused}

      previous &&
          (previous.tenant_id != route.tenant_id or previous.hostname != route.hostname or
             previous.owner_actor_uid != route.owner_actor_uid) ->
        {:error, :route_id_reused}

      previous && route.route_epoch < previous.route_epoch ->
        {:error, :stale_route_epoch}

      previous && route.route_epoch == previous.route_epoch &&
          (live != nil or previous.owner_incarnation != route[:owner_incarnation]) ->
        {:error, :stale_route_epoch}

      previous && route.revocation_version < previous.revocation_version ->
        {:error, :revoked}

      tenant_deny && tenant_deny.revocation_version >= route.revocation_version ->
        {:error, :revoked}

      true ->
        :ok
    end
  end

  defp store_route(state, route) do
    with :ok <- persist_grant(state.store, route) do
      previous = get(state.table, route.route_id)
      :ets.insert(state.table, {route.route_id, route})
      :ets.delete(state.table, {:expired, route.route_id})

      # Only a live grant can carry a stream that this change must cut.
      if previous && not same_grant?(previous, route),
        do: notify(state, {:mesh_route_changed, route.route_id})

      :ok
    end
  end

  defp persist_grant(nil, _), do: :ok

  defp persist_grant(store, route) do
    # Verification time belongs to this replica. It cannot distinguish two
    # grants at the same epoch or certify a binding after a restart.
    saved = grant(%{route | owner_node: to_string(route.owner_node)})

    case Route.put_route(saved, server: store) do
      {:error, :stale_route_epoch} = error ->
        # A pre-upgrade journal may still carry its writer's timestamp.
        with {:ok, snapshot} <- Route.load_all(server: store),
             true <- Enum.any?(snapshot.routes, &same_grant?(&1, saved)) do
          :ok
        else
          _ -> error
        end

      result ->
        result
    end
  catch
    :exit, _ -> {:error, :unavailable}
  end

  defp expire_route(state, route) do
    fence =
      Map.take(route, [
        :tenant_id,
        :hostname,
        :owner_actor_uid,
        :owner_incarnation,
        :route_epoch,
        :revocation_version
      ])

    :ets.insert(state.table, {{:expired, route.route_id}, fence})
    :ets.delete(state.table, route.route_id)
    notify(state, {:mesh_route_changed, route.route_id})
  end

  defp local_deny(state, kind, tenant, subject, expiry, deleted) do
    version = state.vector.tombstone_version + 1

    deny = %{
      kind: kind,
      emitted_at_ms: now(),
      tenant_id: tenant,
      route_id: if(kind == :route, do: subject),
      actor_uid: if(kind == :principal, do: subject),
      revocation_version: version,
      expires_at_ms: if(kind == :principal && expiry, do: expiry, else: deadline(kind, state)),
      deleted: deleted
    }

    seq = state.vector.owners[state.owner] + 1

    case install_deny(state, deny) do
      {:error, _} = error ->
        {:reply, error, state}

      changed ->
        state =
          if changed do
            broadcast(state, {:delta, state.owner, seq, [], [deny]})
            publish(state, state.owner, seq, version)
          else
            state
          end

        {:reply, if(deleted, do: :ok, else: {:ok, state.vector.tombstone_version}), state}
    end
  end

  defp deadline(:tenant, _), do: :infinity
  defp deadline(:route, state), do: now() + state.retention
  defp deadline(:principal, state), do: now() + state.credential_ttl

  defp deny_key(%{kind: :route, route_id: id}), do: {:route, id}
  defp deny_key(%{kind: :tenant, tenant_id: tenant}), do: {:tenant, tenant}

  defp deny_key(%{kind: :principal, tenant_id: tenant, actor_uid: uid}),
    do: {:principal, tenant, uid}

  defp install_deny(state, deny) do
    key = deny_key(deny)
    previous = get(state.denies, key)

    route =
      deny.kind == :route &&
        (get(state.table, deny.route_id) || get(state.table, {:expired, deny.route_id}))

    retired = deny.kind == :route && get(state.retired, deny.route_id)

    cond do
      route && (deny.tenant_id != nil and route.tenant_id != deny.tenant_id) ->
        false

      route && route.revocation_version > deny.revocation_version ->
        false

      previous &&
          {previous.revocation_version, previous.expires_at_ms} >=
            {deny.revocation_version, deny.expires_at_ms} ->
        false

      retired && retired.revocation_version >= deny.revocation_version ->
        false

      deny.kind == :principal and deny.expires_at_ms <= now() ->
        false

      true ->
        # A second credential may expire before the first one.
        deny =
          if previous && deny.kind == :principal do
            %{deny | expires_at_ms: max(previous.expires_at_ms, deny.expires_at_ms)}
          else
            deny
          end

        with :ok <- persist_deny(state.store, key, deny) do
          if deny.kind == :route do
            # The stamp orders the retirements for incremental pulls.
            :ets.insert(state.retired, {deny.route_id, deny, stamp()})
            :ets.delete(state.table, deny.route_id)
            :ets.delete(state.table, {:expired, deny.route_id})
          end

          if !deny[:deleted] and deny.expires_at_ms > now() do
            :ets.insert(state.denies, {key, deny})

            if deny.expires_at_ms != :infinity do
              Process.send_after(self(), {:prune, key, deny}, max(0, deny.expires_at_ms - now()))
            end
          end

          notify(state, {:mesh_tombstone, deny})
          true
        end
    end
  end

  defp persist_deny(nil, _, _), do: :ok

  defp persist_deny(store, key, deny) do
    Route.put_tombstone(key, deny, server: store)
  catch
    :exit, _ -> {:error, :unavailable}
  end

  # Never gate denies on a route vector. A partition can deliver an older
  # owner's tombstone after a more recent snapshot from that owner.
  defp merge(state, owner, seq, routes, tombstones, opts \\ []) do
    defer_seq? = Keyword.get(opts, :defer_seq?, false)

    {changed, version, deny_failed, pending_denies} =
      Enum.reduce(
        tombstones,
        {false, state.vector.tombstone_version, false, state.pending_denies},
        fn tombstone, {changed, version, err, pending} ->
          deny =
            tombstone
            |> Map.put_new_lazy(:expires_at_ms, fn -> deadline(tombstone.kind, state) end)
            |> Map.put_new_lazy(:revocation_version, fn -> Map.fetch!(tombstone, :version) end)

          key = deny_key(deny)

          # A peer's committed denial still cuts local streams if our copy fails,
          # while recording it in pending_denies so durable persistence retries.
          # During read-only replay (store: nil), never clear pending_denies.
          {installed, err, pending} =
            case install_deny(state, deny) do
              {:error, _} ->
                {install_deny(%{state | store: nil}, deny), true,
                 Map.update(pending, key, deny, &newer_deny(&1, deny))}

              true ->
                {true, err, if(is_nil(state.store), do: pending, else: Map.delete(pending, key))}

              false ->
                case {state.store, Map.fetch(pending, key)} do
                  {nil, _} ->
                    {false, err, pending}

                  {store, {:ok, queued}} ->
                    candidate = newer_deny(queued, deny)

                    case persist_deny(store, key, candidate) do
                      :ok -> {false, err, Map.delete(pending, key)}
                      {:error, :stale_version} -> {false, err, Map.delete(pending, key)}
                      {:error, _} -> {false, true, Map.put(pending, key, candidate)}
                    end

                  {_, :error} ->
                    {false, err, pending}
                end
            end

          {installed or changed, max(version, deny.revocation_version), err, pending}
        end
      )

    state = %{state | pending_denies: pending_denies}
    known = Map.get(state.vector.owners, owner, -1)

    {changed, version, route_failed, prewarm} =
      if seq >= known and not MapSet.member?(state.retired_writers, owner) do
        Enum.reduce(routes, {changed, version, false, []}, fn input, {c, v, err, ids} ->
          input =
            input
            |> grant()
            |> Map.put(:owner_incarnation, owner)
            |> Map.put_new(:owner_node, nil)
            |> Map.put_new(:seq, seq)
            |> Map.put_new_lazy(:updated_at_ms, &now/0)

          with {:ok, route} <- normalize(input, state),
               :ok <- admissible(route, state) do
            case store_route(state, route) do
              :ok ->
                ids =
                  if state.swr_ms > 0 and not is_nil(state.runtime_adapter) and
                       owner != state.owner and route.parked == false and
                       is_nil(route.endpoint_verified_at_ms) and
                       (not is_nil(route[:endpoint_name]) or not is_nil(route[:service_url])) and
                       http_url?(route[:upstream_url]),
                     do: [route.route_id | ids],
                     else: ids

                {true, max(v, route.revocation_version), err, ids}

              {:error, :stale_route_epoch} ->
                {c, v, err, ids}

              {:error, _} ->
                {c, v, true, ids}
            end
          else
            _ -> {c, v, err, ids}
          end
        end)
      else
        {changed, version, false, []}
      end

    state =
      Enum.reduce(Enum.reverse(prewarm), state, fn id, acc ->
        enqueue_refresh(acc, id, acc.runtime_adapter, acc.refresh_timeout_ms, acc.endpoint_ttl_ms)
      end)

    failed = deny_failed or route_failed

    state =
      if (failed or defer_seq?) and changed,
        do: %{state | changed_owners: MapSet.put(state.changed_owners, owner)},
        else: state

    state =
      if failed,
        do: %{
          state
          | incomplete: MapSet.put(state.incomplete, owner),
            failed_owners: MapSet.put(state.failed_owners, owner)
        },
        else: state

    cond do
      failed or defer_seq? ->
        if version > state.vector.tombstone_version,
          do: publish_tombstone_version(state, version),
          else: state

      seq > known or version > state.vector.tombstone_version ->
        if seq >= 0,
          do: publish(state, owner, max(seq, known), version),
          else: publish_tombstone_version(state, version)

      changed ->
        advance(state)

      true ->
        state
    end
  end

  defp newer_deny(existing, incoming) do
    chosen =
      if {incoming.revocation_version, incoming.expires_at_ms} >=
           {existing.revocation_version, existing.expires_at_ms},
         do: incoming,
         else: existing

    if existing.kind == :principal and incoming.kind == :principal do
      %{chosen | expires_at_ms: max(existing.expires_at_ms, incoming.expires_at_ms)}
    else
      chosen
    end
  end

  defp flush_pending_denies(%{store: nil} = state), do: state
  defp flush_pending_denies(%{pending_denies: pending} = state) when map_size(pending) == 0, do: state

  defp flush_pending_denies(state) do
    remaining =
      Enum.reduce(state.pending_denies, %{}, fn {key, deny}, acc ->
        case persist_deny(state.store, key, deny) do
          :ok -> acc
          {:error, :stale_version} -> acc
          {:error, _} -> Map.put(acc, key, deny)
        end
      end)

    %{state | pending_denies: remaining}
  end

  defp publish_tombstone_version(state, version) do
    vector = %{state.vector | tombstone_version: max(state.vector.tombstone_version, version)}
    :ets.insert(state.table, {:vector, vector})
    notify(state, {:mesh_route_update, vector})
    %{state | vector: vector}
  end

  defp configured_peers do
    case :application.get_env(:kernel, :sync_nodes_optional) do
      {:ok, peers} when is_list(peers) -> peers
      _ -> []
    end
  end

  defp advance(state), do: publish(state, state.owner, state.vector.owners[state.owner] + 1, 0)

  defp publish(state, owner, seq, version) do
    vector = %{
      owners: Map.put(state.vector.owners, owner, seq),
      tombstone_version: max(state.vector.tombstone_version, version)
    }

    :ets.insert(state.table, {:vector, vector})
    notify(state, {:mesh_route_update, vector})
    %{state | vector: vector}
  end

  defp notify(state, message), do: Enum.each(Map.keys(state.subscribers), &send(&1, message))
  defp broadcast(state, message), do: Enum.each(Map.keys(state.peers), &send(&1, message))

  # A reconnect can replace the RouteSync PID on a remote node. Local
  # replicas have distinct PIDs but share the same node name.
  defp peer_key(peer) when is_pid(peer) and node(peer) == node(), do: peer
  defp peer_key(peer) when is_pid(peer), do: peer_key(node(peer))
  defp peer_key(peer) when is_atom(peer), do: Atom.to_string(peer)
  defp peer_key(peer), do: peer

  # Retirement survives the shorter stream-cut notification window. A stamp
  # limits the answer to the retirements that this node learned after it.
  defp denies(state, since \\ nil) do
    denies = for {_, deny} <- :ets.tab2list(state.denies), deny.kind != :route, do: deny
    newer = if since, do: [{:>, :"$2", since}], else: []
    denies ++ :ets.select(state.retired, [{{:_, :"$1", :"$2"}, newer, [:"$1"]}])
  end

  defp stamp, do: System.unique_integer([:monotonic])

  defp join(state, peers) do
    peers
    |> Enum.reject(&(&1 == self() or MapSet.member?(state.retired_writers, &1)))
    |> Enum.reduce(state, fn peer, state ->
      contacts = Map.put_new(state.peer_contacts, peer_key(peer), nil)
      state = %{state | clustered: true, peer_contacts: contacts}
      pull(put_in(state.peers[peer], nil), peer)
    end)
  end

  defp pull(state, peer) do
    started = System.monotonic_time(:millisecond)

    case state.pulls[peer] do
      {_, in_flight} when started - in_flight < max(div(state.ttl, 2), 1) ->
        state

      {_, in_flight, _} when started - in_flight < max(div(state.ttl, 2), 1) ->
        state

      _ ->
        known =
          Map.drop(
            state.vector.owners,
            Map.keys(state.down) ++ MapSet.to_list(state.incomplete) ++ Map.keys(state.gaps)
          )

        ref = make_ref()
        send(peer, {:pull, self(), Map.put(known, @incremental, true), ref})
        put_in(state.pulls[peer], {ref, started})
    end
  end

  defp sync_store(%{store: nil} = state), do: state
  defp sync_store(%{clustered: true, shared_store: false} = state), do: state

  defp sync_store(state) do
    started = System.monotonic_time(:millisecond)

    case Route.load_all(server: state.store) do
      {:ok, saved} ->
        # Apply durable revocations before allowing the proxy to renew.
        denies = for {_, deny} <- saved.tombstones, do: deny
        replay = %{state | store: nil}
        replay = merge(replay, state.owner, state.vector.owners[state.owner], [], denies)

        replay =
          saved.routes
          |> Enum.reject(fn route ->
            fence = get(state.table, {:expired, route.route_id})
            fence && route.route_epoch <= fence.route_epoch
          end)
          |> Enum.group_by(& &1.owner_incarnation)
          |> Enum.reduce(replay, fn {owner, routes}, acc ->
            seq = Enum.max([Map.get(acc.vector.owners, owner, 0) | Enum.map(routes, & &1.seq)])
            merge(acc, owner, seq, routes, [])
          end)

        fresh_at =
          if map_size(replay.pending_denies) == 0,
            do: max(state.fresh_at, started),
            else: state.fresh_at

        %{replay | store: state.store, fresh_at: fresh_at}

      _ ->
        state
    end
  catch
    :exit, _ -> state
  end

  defp hold(state, owner) do
    update_in(state.down, fn timers ->
      Map.put_new_lazy(timers, owner, fn ->
        ref = make_ref()
        Process.send_after(self(), {:expire, owner, ref, now() + state.ttl}, state.ttl)
        ref
      end)
    end)
  end

  defp expire_owner(state, owner, deadline) do
    expired =
      for {id, route} when is_binary(id) <- :ets.tab2list(state.table),
          owner in [route.owner_incarnation, route.owner_node] do
        expire_route(state, route)
        # Cut local streams without retiring the remote owner's ID.
        notify(
          state,
          {:mesh_tombstone,
           %{
             kind: :route,
             tenant_id: route.tenant_id,
             route_id: id,
             reason: :lease_expired,
             emitted_at_ms: deadline,
             revocation_version: route.revocation_version
           }}
        )

        route.owner_incarnation
      end

    state = %{
      state
      | down: Map.delete(state.down, owner),
        incomplete:
          if(MapSet.member?(state.retired_writers, owner),
            do: MapSet.delete(state.incomplete, owner),
            else: Enum.into(expired, state.incomplete)
          )
    }

    if expired == [], do: state, else: advance(state)
  end

  @impl true
  def handle_info(_, %{retiring: true} = state), do: {:noreply, state}

  def handle_info(:sync_authority, state) do
    if state.sync_timer, do: Process.cancel_timer(state.sync_timer)
    state = state |> flush_pending_denies() |> sync_store()
    state = Enum.reduce(Map.keys(state.peers), state, &pull(&2, &1))
    timer = Process.send_after(self(), :sync_authority, max(div(state.ttl, 4), 1))
    {:noreply, %{state | sync_timer: timer}}
  end

  def handle_info({ref, :join, @group, members}, %{pg_ref: ref} = state),
    do: {:noreply, join(state, members)}

  def handle_info({ref, :leave, @group, members}, %{pg_ref: ref} = state) do
    state =
      Enum.reduce(members, state, fn peer, state ->
        {owner, state} = pop_in(state.peers[peer])
        state = %{
          state
          | pulls: Map.delete(state.pulls, peer),
            answered: Map.delete(state.answered, peer)
        }

        if owner, do: hold(state, owner), else: state
      end)

    {:noreply, state}
  end

  def handle_info({:mesh_peer_retired, {peer, owner}}, state) do
    peers = Map.delete(state.peers, peer)
    key = peer_key(peer)
    contacts = Map.delete(state.peer_contacts, owner)

    # A delayed retirement must not drop a replacement on the same node.
    contacts =
      if Enum.any?(Map.keys(peers), &(peer_key(&1) == key)),
        do: contacts,
        else: Map.delete(contacts, key)

    state = %{
      state
      | peers: peers,
        pulls: Map.delete(state.pulls, peer),
        answered: Map.delete(state.answered, peer),
        gaps: Map.delete(state.gaps, owner),
        peer_contacts: contacts,
        clustered: contacts != %{},
        retired_writers: state.retired_writers |> MapSet.put(owner) |> MapSet.put(peer)
    }

    {:noreply, expire_owner(state, owner, now())}
  end

  # Send only what the peer can lack. A member gets each delta in order, so
  # after one full answer it lacks nothing up to the sequence that it names. A
  # peer that lost a delta or could not store one does not name this owner, and
  # then gets everything again. A change can miss a peer that asks before this
  # node sees it join, so the first answer to a member is always a full one.
  #
  # A peer of the previous release does not track its gaps: it can name a
  # sequence and still lack an earlier grant. It gets everything each time.
  def handle_info({:pull, peer, known, ref}, state) do
    seq = state.vector.owners[state.owner]
    stamp = stamp()
    from = known[state.owner]
    incremental = is_map_key(known, @incremental)
    since = if incremental and from, do: state.answered[peer]
    send(peer, {:owner, self(), state.owner, seq, denies(state, since)})

    unless since && from >= seq do
      list_routes(table: state.table)
      |> Enum.filter(&(&1.owner_incarnation == state.owner and (is_nil(since) or &1.seq > from)))
      |> Enum.chunk_every(256)
      |> Enum.each(&send(peer, {:delta, state.owner, seq, &1, []}))
    end

    send(peer, {:complete, self(), state.owner, ref})

    answered =
      if incremental and is_map_key(state.peers, peer),
        do: Map.put(state.answered, peer, stamp),
        else: state.answered

    {:noreply, %{state | answered: answered}}
  end

  def handle_info({:owner, peer, owner, seq, denies}, state)
      when is_map_key(state.peers, peer) do
    state = put_in(state.peers[peer], owner)

    pulls =
      case state.pulls[peer] do
        {ref, started} -> Map.put(state.pulls, peer, {ref, started, seq})
        {ref, started, _} -> Map.put(state.pulls, peer, {ref, started, seq})
        _ -> state.pulls
      end

    state = %{
      state
      | down: Map.delete(state.down, owner),
        incomplete: MapSet.put(state.incomplete, owner),
        failed_owners: MapSet.delete(state.failed_owners, owner),
        pulls: pulls
    }

    # Do not advance the owner's seq until {:complete, ...} confirms every chunk persisted.
    known = Map.get(state.vector.owners, owner, -1)
    {:noreply, merge(state, owner, known, [], denies, defer_seq?: true)}
  end

  def handle_info({:owner, _, _, _, _}, state), do: {:noreply, state}

  def handle_info({:complete, peer, owner, ref}, state) do
    state = flush_pending_denies(state)

    pull_match =
      case state.pulls[peer] do
        {^ref, started, pull_seq} -> {started, pull_seq}
        {^ref, started} -> {started, nil}
        _ -> nil
      end

    case pull_match do
      {started, pull_seq} when :erlang.map_get(peer, state.peers) == owner ->
        if MapSet.member?(state.failed_owners, owner) or map_size(state.pending_denies) > 0 do
          {:noreply,
           %{
             state
             | pulls: Map.delete(state.pulls, peer),
               failed_owners: MapSet.delete(state.failed_owners, owner),
               incomplete: MapSet.put(state.incomplete, owner)
           }}
        else
          # A leave never removes the missing writer from this lower bound.
          # Even a peer with no routes can revoke another owner's grant.
          known = Map.get(state.vector.owners, owner, -1)
          owner_changed? = MapSet.member?(state.changed_owners, owner)

          state =
            cond do
              is_integer(pull_seq) and pull_seq > known ->
                publish(state, owner, pull_seq, 0)

              owner_changed? ->
                advance(state)

              true ->
                state
            end

          key = peer_key(peer)

          contacts =
            if Map.has_key?(state.peer_contacts, owner) do
              state.peer_contacts |> Map.delete(key) |> Map.put(owner, started)
            else
              Map.put(state.peer_contacts, key, started)
            end

          times = Map.values(contacts)

          fresh_at =
            if state.shared_store or nil in times,
              do: state.fresh_at,
              else: max(state.fresh_at, Enum.min(times))

          {:noreply,
           %{
             state
             | incomplete: MapSet.delete(state.incomplete, owner),
               changed_owners: MapSet.delete(state.changed_owners, owner),
               gaps: if(state.gaps[owner] < started, do: Map.delete(state.gaps, owner), else: state.gaps),
               pulls: Map.delete(state.pulls, peer),
               peer_contacts: contacts,
               fresh_at: fresh_at
           }}
        end

      _ ->
        {:noreply, state}
    end
  end

  def handle_info({:delta, owner, seq, routes, denies}, state),
    do:
      {:noreply,
       merge(state, owner, seq, routes, denies,
         defer_seq?: MapSet.member?(state.incomplete, owner)
       )}

  def handle_info({:expire, owner, ref, deadline}, state) do
    if state.down[owner] == ref do
      {:noreply, expire_owner(state, owner, deadline)}
    else
      {:noreply, state}
    end
  end

  def handle_info({:prune, key, deny}, state) do
    :ets.delete_object(state.denies, {key, deny})
    {:noreply, state}
  end

  def handle_info({:refresh_result, pid, route, result}, state) do
    case state.refreshing[route.route_id] do
      {ref, ^pid, ^route, false} ->
        {_, state} =
          case result do
            {:ok, resolved} -> apply_refresh(route, resolved, state)
            {:error, _} -> apply_invalidate_endpoint(route, state)
          end

        {:noreply, %{state | refreshing: Map.put(state.refreshing, route.route_id, {ref, pid, route, true})}}

      _ ->
        {:noreply, state}
    end
  end

  def handle_info({:DOWN, ref, :process, pid, _reason}, state) do
    cond do
      route_id = state.refresh_refs[ref] ->
        state = %{state | refresh_refs: Map.delete(state.refresh_refs, ref)}

        state =
          case Map.pop(state.refreshing, route_id) do
            {{^ref, ^pid, route, false}, refreshing} ->
              {_, state} = apply_invalidate_endpoint(route, %{state | refreshing: refreshing})
              state

            {{^ref, ^pid, _route, true}, refreshing} ->
              %{state | refreshing: refreshing}

            {nil, _} ->
              state
          end

        {:noreply, drain_refresh_queue(state)}

      state.subscribers[pid] == ref ->
        {:noreply, %{state | subscribers: Map.delete(state.subscribers, pid)}}

      true ->
        {:noreply, state}
    end
  end
end
