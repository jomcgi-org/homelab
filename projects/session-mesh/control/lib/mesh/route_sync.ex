defmodule Mesh.RouteSync do
  @moduledoc """
  Route ownership is independent of sessions. One writer serializes grants,
  retirement and peer snapshots. Request handlers read protected ETS directly.

  A route epoch fences owners. The revocation clock fences grants. A route ID
  stays retired after its short-lived deny record expires.

  A named route is an alias that a caller chose. Only `rebind_named_route/2`
  moves it to another actor of the same tenant or revives it. Each rebind
  raises the rebind generation, the epoch and the revocation version together,
  so a peer can tell it from a stale or conflicting grant.

  A caller chooses an alias, and a word ID comes from a small set, so two
  replicas can pick the same name at once. Only a transaction in a shared store
  decides that. Without one, a writer that has peers refuses these routes.

  Set :expected_peers (or :cluster_peers) to the cluster's stable node names
  to require contact after restart. Local replicas can use :node_incarnation
  IDs. Update this list for future starts when retiring a writer.

  A grant has no deadline of its own. It leaves this table when its writer is
  gone for the lease TTL. With a shared store, `recover_routes/3` lets another
  replica take over such a grant, so a saved URL does not depend on one replica.
  """
  use GenServer

  alias Mesh.Ingress.{AppRoutes, Hostname}
  alias Mesh.Store.Route
  @group {__MODULE__, :owners}
  # A key in the vector of a pull. It tells that the sender keeps :gaps and can
  # take an incremental answer. Owners are strings, and the previous release
  # reads only its own owner from the vector, so it ignores this key.
  @incremental {__MODULE__, :incremental}
  # Another such key. It tells that the sender takes :endpoint_verified. The
  # previous release has no clause for that message and would stop on it.
  @endpoint_freshness {__MODULE__, :endpoint_freshness}
  # A final answer of the store: the name has another binding. No retry helps.
  @superseded [:not_found, :route_id_reused, :stale_route_epoch]
  @settled [:stale_version, :not_found, :route_id_reused, :stale_route_epoch]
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
    parked: false,
    route_kind: :ephemeral,
    rebind_generation: 0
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

  @doc """
  Store an ephemeral word route or reuse an existing live word route matching
  `match_fields`. Serialized locally and under the shared store lock across
  replicas so concurrent launches never mint duplicate word IDs for one actor.
  """
  @spec ensure_word_route(map(), [atom()], keyword()) :: {:ok, map()} | {:error, atom()}
  def ensure_word_route(route, match_fields, opts \\ []) do
    GenServer.call(server(opts), {:ensure_word_route, route, match_fields})
  end

  @doc """
  Bind an alias to one actor, or update the grant of the actor that has it.
  Without a `:route_epoch`, the writer gives an update the next epoch. With
  `:expected_rebind_generation`, a rebind that came first refuses the update.
  """
  @spec put_named_route(map(), keyword()) ::
          {:ok, map()} | {:ok, map(), map() | nil} | {:error, atom()}
  def put_named_route(route, opts \\ []) do
    expected = opts[:expected_rebind_generation]
    return_previous = opts[:return_previous] == true

    GenServer.call(
      server(opts),
      {:put_named, route, opts[:revocation_version], expected, return_previous}
    )
  end

  @doc """
  Move an alias to another actor of its tenant, or revive a retired alias. This
  is an admin action: the caller must authorize and audit it first.
  """
  @spec rebind_named_route(map(), keyword()) :: {:ok, map()} | {:error, atom()}
  def rebind_named_route(route, opts \\ []) do
    GenServer.call(server(opts), {:rebind_named, route, opts[:revocation_version]})
  end

  @doc """
  The tenant and owner of an alias that is live or whose lease expired. A
  retired alias has none.
  """
  @spec named_route(String.t(), keyword()) :: {:ok, map()} | {:error, :not_found}
  def named_route(id, opts \\ []) do
    table = table(opts)

    case get(table, id) || get(table, {:expired, id}) do
      %{route_kind: :named} = route -> {:ok, route}
      _ -> {:error, :not_found}
    end
  rescue
    ArgumentError -> {:error, :not_found}
  end

  @doc """
  Whether this node knows the ID as live, expired, retired or denied. This read
  only avoids a collision. The writer refuses a taken ID again.
  """
  @spec route_id_taken?(String.t(), keyword()) :: boolean()
  def route_id_taken?(id, opts \\ []) do
    table = table(opts)
    %{denies: denies, retired: retired} = get(table, :tables)

    :ets.member(table, id) or :ets.member(table, {:expired, id}) or :ets.member(retired, id) or
      :ets.member(denies, {:route, id})
  rescue
    # Without a table there is no route. The writer decides when it is back.
    ArgumentError -> false
  end

  @doc "Whether this node knows that the ID is retired."
  @spec route_retired?(String.t(), keyword()) :: boolean()
  def route_retired?(id, opts \\ []) do
    %{retired: retired} = get(table(opts), :tables)
    :ets.member(retired, id)
  rescue
    ArgumentError -> false
  end

  @doc """
  The tenant, owner and generation that an alias is bound to, or nil for an
  ephemeral route, which never moves.
  """
  @spec owner_binding(map()) :: {String.t(), String.t(), non_neg_integer()} | nil
  def owner_binding(%{route_kind: :named} = route),
    do: {route.tenant_id, route.owner_actor_uid, route.rebind_generation}

  def owner_binding(_), do: nil

  @doc """
  Names the binding of a route for state that belongs to the owner, such as a
  confirmation or a pseudonym. An alias can move to an actor that did not earn
  the state of the previous one, and can move back.
  """
  @spec binding_id(map()) :: String.t()
  def binding_id(route) do
    case owner_binding(route) do
      nil ->
        route.route_id

      {tenant, owner, generation} ->
        # The size keeps two pairs of tenant and owner apart.
        "#{route.route_id}##{generation}##{byte_size(tenant)}##{tenant}##{owner}"
    end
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
      route && hidden?(table, route) -> {:error, :not_found}
      route -> {:ok, route}
      opts[:runtime_fallback] && tenant -> fallback(tenant, id, previous, opts)
      true -> {:error, :not_found}
    end
  rescue
    ArgumentError -> {:error, :not_found}
  end

  # The lease of a known route expired with its writer. Its own grant has the
  # owner and the epoch, which an answer of the runtime cannot replace.
  defp fallback(tenant, id, previous, opts) do
    if previous, do: recover_routes(tenant, {:route, id}, opts)

    cond do
      previous && get(table(opts), id) ->
        lookup_route(id, Keyword.delete(opts, :runtime_fallback))

      runtime_id?(id, opts) ->
        from_runtime(tenant, id, opts)

      true ->
        {:error, :not_found}
    end
  end

  @doc """
  Take over the expired grants of `{:route, id}` or `{:owner, actor_uid}` whose
  writer is gone. Only the shared store can decide that no retirement and no
  other replica came first, so without one this changes nothing. The owner, the
  audience and the rebind generation stay, and the epoch goes up.
  """
  @spec recover_routes(String.t(), {:route | :owner, String.t()}, keyword()) :: :ok
  def recover_routes(tenant, match, opts \\ []) do
    if orphans(table(opts), tenant, match) != [],
      do: GenServer.call(server(opts), {:recover, tenant, match})

    :ok
  rescue
    ArgumentError -> :ok
  catch
    :exit, _ -> :ok
  end

  defp orphans(table, tenant, {:route, id}) do
    if match?(%{tenant_id: ^tenant}, get(table, {:expired, id})), do: [id], else: []
  end

  defp orphans(table, tenant, {:owner, uid}) do
    for {{:expired, id}, %{tenant_id: ^tenant, owner_actor_uid: ^uid}} <- :ets.tab2list(table),
        do: id
  end

  # The runtime may supply only ephemeral routes. An alias needs a claim here,
  # and a word ID must name the configured shard.
  defp runtime_id?(id, opts) do
    Hostname.hex_route_id?(id) or
      (Hostname.hostname_opts(opts)[:allow_words] and Hostname.word_route_id?(id, opts[:shard]))
  end

  defp from_runtime(tenant, id, opts) do
    opts = Keyword.put_new_lazy(opts, :config, &Mesh.Config.default/0)
    {adapter, runtime_opts} = Mesh.Runtime.adapter(opts)

    with {:ok, %{tenant_id: ^tenant} = result} <- adapter.lookup_route(tenant, id, runtime_opts),
         ^id <- Map.get(result, :route_id, id) do
      route =
        result
        |> runtime_audience()
        |> Map.take(
          Map.keys(@defaults) ++ [:shard, :tenant_id, :hostname, :upstream_protocol, :http2]
        )
        |> Map.merge(%{route_id: id, route_kind: :ephemeral, rebind_generation: 0})
        |> Map.put_new(:shard, opts[:shard])
        |> Map.put_new(:owner_actor_uid, Map.get(result, :actor_uid))
        |> Map.put_new(:owner_zone, Map.get(result, :zone))
        |> Map.put_new(:upstream_url, Map.get(result, :endpoint))

      # The runtime knows no audience of a managed app. Its hex host would admit
      # callers that the audience of its word route refuses.
      with false <- AppRoutes.hidden?(route, AppRoutes.managed_zones(opts)),
           {:ok, route} <- resolve_runtime_route(route, adapter, runtime_opts) do
        # A revoke or a newer grant may have won the race with the runtime.
        put_route(route, opts)
        lookup_route(id, Keyword.delete(opts, :runtime_fallback))
      else
        _ -> {:error, :not_found}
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

      case resolve(route, adapter, runtime_opts, pinned_activation(route)) do
        {:ok, resolved} ->
          GenServer.call(server(opts), {:refresh, route, resolved})

        {:error, _} = error ->
          if verified || route.upstream_url,
            do: GenServer.call(server(opts), {:invalidate_endpoint, route})
          error
      end
    end
  end

  # Pin the first selector lookup to its publisher. Later refreshes ask for the
  # current incarnation so replacement is observable. A restart forgets the
  # verification time, but only a resolved grant names a runtime target. Without
  # that check, an actor that resumed in the meantime would never resolve again.
  defp pinned_activation(route) do
    if is_nil(route[:endpoint_verified_at_ms]) and is_nil(route[:service_url]) and
         is_nil(route[:runtime_ref]),
       do: route.activation_id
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

  @doc """
  The first time at which `endpoint_current?/2` is false, or nil for a static
  route.
  """
  def endpoint_expires_at(route, opts) do
    {ttl, _swr} = endpoint_windows(opts)

    case route[:endpoint_verified_at_ms] do
      nil -> if endpoint_current?(route, opts), do: nil, else: 0
      # The clock can have gone back since.
      verified -> min(verified, now()) + ttl
    end
  end

  @doc false
  def endpoint_windows(opts) do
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

  # A grant from before :runtime_ref existed names no runtime target. A grant
  # without a kind is ephemeral.
  defp grant(route) do
    route
    |> Map.delete(:endpoint_verified_at_ms)
    |> Map.put_new(:runtime_ref, nil)
    |> Map.put_new(:route_kind, :ephemeral)
    |> Map.put_new(:rebind_generation, 0)
  end

  # The previous release refuses a journal with an atom that it does not know.
  # Send and store an ephemeral grant in its form, so that a rollback can start.
  defp portable(%{route_kind: :ephemeral} = route),
    do: Map.drop(route, [:route_kind, :rebind_generation])

  defp portable(route), do: route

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

  @doc """
  Retire a route. For an alias, `:expected_owner_uid` and
  `:expected_rebind_generation` name the binding that the caller means. A late
  call then cannot end the binding of the next owner: it gets `:not_found` or
  `:stale_route_epoch`. Give `route_kind: :named` as well, so that this node
  keeps the name rebindable when it does not know the alias.
  """
  def revoke_route(tenant, id, opts \\ []) do
    case Keyword.take(opts, [:expected_owner_uid, :expected_rebind_generation, :route_kind]) do
      [] -> revoke(:route, tenant, id, opts)
      expected -> GenServer.call(server(opts), {:retire_binding, tenant, id, expected})
    end
  end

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

  @doc """
  Subscribes and also gets `{:mesh_route_verified, id}` for each new route and
  each new verification of an endpoint. The other subscribers need neither.
  """
  def watch(pid \\ self(), opts \\ []), do: GenServer.call(server(opts), {:watch, pid})

  @doc "The live denies, for a copy of this table. An alias or an ID that is only retired has none."
  def list_denies(opts \\ []) do
    %{denies: denies} = get(table(opts), :tables)
    for {_, deny} <- :ets.tab2list(denies), deny.expires_at_ms > now(), do: deny
  rescue
    ArgumentError -> []
  end

  @doc """
  The live routes. As `lookup_route/2`, this leaves out a route of a managed zone
  that has no audience. A writer that must know each taken ID sets
  `:include_hidden`.
  """
  @spec list_routes(keyword()) :: [map()]
  def list_routes(opts \\ []) do
    table = table(opts)
    %{denies: denies} = get(table, :tables)

    for {id, route} when is_binary(id) <- :ets.tab2list(table),
        not denied?(denies, route.tenant_id, id, nil, route),
        opts[:include_hidden] || not hidden?(table, route) do
      route
    end
    |> Enum.sort_by(& &1.route_id)
  rescue
    ArgumentError -> []
  end

  # A grant can come from the runtime, a peer or the store, and from before the
  # configuration managed its zone. So check it on each read.
  defp hidden?(table, route), do: AppRoutes.hidden?(route, get(table, :managed_zones) || [])
  defp managed?(state, route), do: route[:owner_zone] in get(state.table, :managed_zones)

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
    grant = portable(%{route | route_epoch: route.route_epoch + 1})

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
      managed_zones: AppRoutes.managed_zones(opts),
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

    ingress = if opts[:config], do: opts[:config].wedges.ingress, else: %{}
    named_routes = opts[:named_routes] || Map.get(ingress, :named_routes, %{})

    state = %{
      route_id_format: opts[:route_id_format] || Map.get(ingress, :route_id_format, :hex),
      named_routes: %{
        enabled: Map.get(named_routes, :enabled, false) == true,
        reserved_aliases:
          Hostname.reserved_aliases(%{
            named_routes: named_routes,
            auth_host: opts[:auth_host] || ingress[:auth_host],
            sandbox_domain: opts[:sandbox_domain] || ingress[:sandbox_domain]
          })
      },
      store: route_store(opts),
      shared_store: match?(%{adapters: %{route_store: %{backend: :postgres}}}, opts[:config]),
      clustered: contacts != %{} or Keyword.get(opts, :clustered, Node.alive?()),
      clustered_config: Keyword.get(opts, :clustered, false) == true,
      started_at: started,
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
      watchers: MapSet.new(),
      peers: %{},
      # Peer PID => stamp of the last answer that it got while it was a member.
      answered: %{},
      # The members that take :endpoint_verified.
      freshness_peers: MapSet.new(),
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

            not Hostname.hex_route_id?(route.route_id) and
                not match?({:ok, _}, normalize(route, state)) ->
              # The configuration no longer permits this name. Keep its fence.
              expire_route(state, route)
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
    for route <- all_routes(state.table), do: expire_route(state, route)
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

  def handle_call({:watch, pid}, from, state),
    do: handle_call({:subscribe, pid}, from, update_in(state.watchers, &MapSet.put(&1, pid)))

  def handle_call({:subscribe, pid}, _, state) do
    subscribers = Map.put_new_lazy(state.subscribers, pid, fn -> Process.monitor(pid) end)
    {:reply, :ok, %{state | subscribers: subscribers}}
  end

  def handle_call({:lag, lag}, _, state) do
    :ets.insert(state.table, {:lag, lag})
    {:reply, :ok, state}
  end

  def handle_call({:put, route, version}, _, state) do
    state = catch_up(state, route[:route_id])

    {reply, state} =
      if shared_name?(route, state) and split?(state),
        do: {{:error, :shared_store_required}, state},
        else: put_route_state(route, version, state)

    {:reply, reply, state}
  end

  def handle_call({:ensure_word_route, route, match_fields}, _, state) do
    state = catch_up(state, route[:route_id])

    {reply, state} =
      if split?(state),
        do: {{:error, :shared_store_required}, state},
        else: ensure_word_route_state(route, match_fields, state)

    {:reply, reply, state}
  end

  def handle_call({:put_named, route, version, expected, return_previous}, _, state) do
    state = catch_up(state, route[:route_id])
    previous_live = get(state.table, route[:route_id])
    previous = is_integer(expected) && previous_route(state, route[:route_id])

    {reply, state} =
      if previous && generation(previous) != expected,
        do: {{:error, :stale_route_epoch}, state},
        else: put_named_state(route, version, state)

    reply =
      case {return_previous, reply} do
        {true, {:ok, published}} -> {:ok, published, previous_live}
        {_, result} -> result
      end

    {:reply, reply, state}
  end

  def handle_call({:rebind_named, route, version}, _, state) do
    {reply, state} = rebind_named_state(route, version, catch_up(state, route[:route_id]))
    {:reply, reply, state}
  end

  def handle_call({:recover, tenant, match}, _, %{shared_store: true} = state),
    do: {:reply, :ok, recover(state, tenant, match)}

  def handle_call({:recover, _, _}, _, state), do: {:reply, :ok, state}

  def handle_call({:delete, id}, _, state) do
    state = catch_up(state, id)
    route = get(state.table, id)
    tenant = route && route.tenant_id
    local_deny(state, :route, tenant, id, nil, true)
  end

  def handle_call({:retire_binding, tenant, id, expected}, _, state) do
    state = catch_up(state, id)

    case expected_binding(state, id, expected) do
      :ok -> local_deny(state, :route, tenant, id, nil, false, expected)
      error -> {:reply, error, state}
    end
  end

  def handle_call({:deny, :route, tenant, id, expiry}, _, state) do
    local_deny(catch_up(state, id), :route, tenant, id, expiry, false)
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
        known = current.endpoint_verified_at_ms || 0
        time = max(known, resolved.endpoint_verified_at_ms)
        updated = %{current | endpoint_verified_at_ms: time}
        :ets.insert(state.table, {updated.route_id, updated})
        verified(state, updated.route_id)
        # An older check changes nothing here. The time can then be that of a
        # peer, which this node must not send on.
        if is_integer(time) and time > known, do: share_verification(state, updated)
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

  # Send an age, not a time, because the clocks of two nodes can differ. A peer
  # can do without this message, so do not wait for a busy or lost connection.
  defp share_verification(state, %{parked: false} = route) do
    if state.endpoint_ttl_ms > 0 and MapSet.size(state.freshness_peers) > 0 and
         http_url?(route.upstream_url) do
      message =
        {:endpoint_verified, route.route_id, route.route_epoch, route.activation_id,
         route.runtime_ref, route.upstream_url, max(0, now() - route.endpoint_verified_at_ms)}

      Enum.each(state.freshness_peers, &:erlang.send(&1, message, [:nosuspend, :noconnect]))
    end
  end

  defp share_verification(_, _), do: :ok

  # A check by this node that still runs is newer evidence than the message of a
  # peer. A later time here would hide its failure.
  defp checking?(state, id), do: match?({_, _, _, false}, state.refreshing[id])

  defp named?(route), do: Map.get(route, :route_kind) == :named

  # A live grant, or the fence of one whose lease expired.
  defp previous_route(state, id), do: get(state.table, id) || get(state.table, {:expired, id})

  # Another replica may have changed this name in the shared store. A hex ID has
  # one minter, so it needs no read.
  defp catch_up(%{shared_store: true} = state, id) when is_binary(id),
    do: if(Hostname.hex_route_id?(id), do: state, else: sync_store(state))

  defp catch_up(state, _), do: state

  # The store holds each committed retirement and deny, and its lock admits one
  # writer for an epoch. A former writer that comes back reads the new epoch.
  defp recover(state, tenant, match) do
    {saved, state} = load_store(state)

    if peers_known?(state) do
      for(id <- orphans(state.table, tenant, match), route <- saved, route.route_id == id, do: route)
      |> Enum.reject(&live_writer?(state, &1.owner_incarnation))
      |> Enum.reduce(state, fn route, state ->
        route = Map.merge(@defaults, grant(route))

        case put_route_state(%{route | route_epoch: route.route_epoch + 1}, nil, state) do
          {{:ok, _}, state} -> state
          # Another replica can win. Take its grant.
          {_, state} -> sync_store(state)
        end
      end)
    else
      state
    end
  end

  # After a start, a missing writer can be a peer that did not answer yet. A
  # takeover would then cut its live streams.
  defp peers_known?(state) do
    contacts = Map.values(state.peer_contacts)

    monotonic() - state.started_at >= state.ttl or
      (contacts != [] and nil not in contacts and nil not in Map.values(state.peers))
  end

  defp live_writer?(state, owner),
    do: owner == state.owner or owner in Map.values(state.peers) or is_map_key(state.down, owner)

  # Without a shared store, peers cannot decide which of two claims came first.
  # Keep the guard even after peer retirement if distribution is alive or
  # clustering was explicitly configured.
  defp split?(state),
    do: (state.clustered or state.clustered_config or Node.alive?()) and not state.shared_store

  defp shared_name?(route, state) do
    named?(route) or
      (state.route_id_format == :words and
         Hostname.word_route_id?(route[:route_id], route[:shard]))
  end

  # An alias has no part in the audience and the lifecycle of a managed app, so
  # its zone gets none, whoever asks.
  defp put_named_state(_, _, %{named_routes: %{enabled: false}} = state),
    do: {{:error, :forbidden}, state}

  defp put_named_state(route, version, state) do
    cond do
      managed?(state, route) -> {{:error, :forbidden}, state}
      split?(state) -> {{:error, :shared_store_required}, state}
      true -> do_put_named_state(route, version, state)
    end
  end

  defp do_put_named_state(%{route_id: id} = route, version, state) do
    previous = previous_route(state, id) || %{route_epoch: 0}
    epoch = Map.get(route, :route_epoch) || previous.route_epoch + 1

    route
    |> Map.merge(%{
      route_kind: :named,
      shard: nil,
      route_epoch: epoch,
      # An update keeps the fences of the last rebind.
      rebind_generation: Map.get(previous, :rebind_generation, 0),
      revocation_version:
        max(Map.get(route, :revocation_version) || 0, previous[:revocation_version] || 0)
    })
    |> put_route_state(version, state)
  end

  defp do_put_named_state(_, _, state), do: {{:error, :invalid_route}, state}

  defp rebind_named_state(_, _, %{named_routes: %{enabled: false}} = state),
    do: {{:error, :forbidden}, state}

  defp rebind_named_state(route, version, state) do
    cond do
      managed?(state, route) -> {{:error, :forbidden}, state}
      split?(state) -> {{:error, :shared_store_required}, state}
      true -> do_rebind_named_state(route, version, state)
    end
  end

  defp do_rebind_named_state(%{route_id: id, tenant_id: tenant} = route, version, state) do
    live = get(state.table, id)
    previous = live || get(state.table, {:expired, id}) || get(state.retired, id)
    requested = version || Map.get(route, :revocation_version) || 0
    killed = get(state.denies, {:tenant, tenant})

    cond do
      is_nil(previous) ->
        put_named_state(route, version, state)

      not named?(previous) or previous.tenant_id != tenant ->
        {{:error, :route_id_reused}, state}

      # A rebind picks its own version, which must not lift a tenant kill.
      killed && killed.revocation_version >= max(requested, (live && live.revocation_version) || 0) ->
        {{:error, :revoked}, state}

      true ->
        route
        |> Map.merge(%{
          route_kind: :named,
          shard: nil,
          rebind_generation: previous.rebind_generation + 1,
          route_epoch: max(previous.route_epoch + 1, Map.get(route, :route_epoch) || 1),
          revocation_version:
            Enum.max([
              state.vector.tombstone_version + 1,
              previous.revocation_version + 1,
              requested
            ])
        })
        |> put_route_state(nil, state, :rebind)
    end
  end

  defp do_rebind_named_state(_, _, state), do: {{:error, :invalid_route}, state}

  defp ensure_word_route_state(route, match_fields, state) do
    seq = state.vector.owners[state.owner] + 1

    with {:ok, normalized} <- normalize(route, state) do
      case find_word_route(state.table, normalized, match_fields) do
        %{} = existing ->
          {{:ok, existing}, state}

        nil ->
          candidate =
            normalized
            |> Map.put(:owner_incarnation, state.owner)
            |> Map.merge(%{owner_node: node(), seq: seq, updated_at_ms: now()})

          with :ok <- admissible(candidate, state, :put) do
            case persist_word_grant(state.store, candidate, match_fields) do
              :ok ->
                commit_route_ets(state, candidate)
                state = publish(state, state.owner, seq, candidate.revocation_version)
                broadcast(state, {:delta, state.owner, seq, [portable(candidate)], []})
                {{:ok, candidate}, state}

              {:existing, existing} ->
                state =
                  state
                  |> sync_store()
                  |> recover(existing.tenant_id, {:route, existing.route_id})

                # The store keeps an ephemeral grant without all of its fields.
                known = Map.merge(@defaults, grant(existing))
                {{:ok, get(state.table, existing.route_id) || known}, state}

              error ->
                {error, state}
            end
          else
            error -> {error, state}
          end
      end
    else
      error -> {error, state}
    end
  end

  defp all_routes(table), do: list_routes(table: table, include_hidden: true)

  defp find_word_route(table, route, match_fields) do
    all_routes(table)
    |> Enum.sort_by(& &1.route_id)
    |> Enum.find(fn existing ->
      existing.route_kind == :ephemeral and
        Hostname.word_route_id?(existing.route_id, route.shard) and
        Enum.all?(match_fields, &(existing[&1] == route[&1]))
    end)
  end

  defp persist_word_grant(nil, _, _), do: :ok

  defp persist_word_grant(store, route, match_fields) do
    saved = portable(grant(%{route | owner_node: to_string(route.owner_node)}))
    Route.put_word_if_absent(saved, match_fields, server: store)
  catch
    :exit, _ -> {:error, :unavailable}
  end

  defp commit_route_ets(state, route) do
    previous = get(state.table, route.route_id)
    :ets.insert(state.table, {route.route_id, route})
    :ets.delete(state.table, {:expired, route.route_id})

    if :ets.member(state.retired, route.route_id) do
      :ets.delete(state.retired, route.route_id)
      :ets.delete(state.denies, {:route, route.route_id})
    end

    if previous && not same_grant?(previous, route),
      do: notify(state, {:mesh_route_changed, route.route_id})

    verified(state, route.route_id)
  end

  defp put_route_state(route, version, state, mode \\ :put) do
    seq = state.vector.owners[state.owner] + 1

    with {:ok, route} <- normalize(route, state),
         route =
           %{route | revocation_version: version || route.revocation_version}
           |> Map.put(:owner_incarnation, state.owner),
         :ok <- admissible(route, state, mode),
         route = Map.merge(route, %{owner_node: node(), seq: seq, updated_at_ms: now()}),
         :ok <- store_route(state, route) do
      state = publish(state, state.owner, seq, route.revocation_version)
      broadcast(state, {:delta, state.owner, seq, [portable(route)], []})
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
    kind = Map.get(input, :route_kind, :ephemeral)
    generation = Map.get(input, :rebind_generation, 0)

    host_opts = [
      route_kind: kind,
      route_id_format: state.route_id_format,
      named_routes: state.named_routes.enabled,
      reserved_aliases: state.named_routes.reserved_aliases
    ]

    with true <- valid_kind?(kind, generation, shard),
         {:ok, host} <- Hostname.format_host(shard, id, state.domain, host_opts),
         ^host <- Map.get(input, :hostname, host) do
      {:ok, @defaults |> Map.merge(input) |> Map.put(:hostname, host)}
    else
      false -> {:error, :invalid_route}
      _ -> {:error, :invalid_host}
    end
  end

  defp normalize(_, _), do: {:error, :invalid_route}

  defp valid_kind?(:ephemeral, 0, _), do: true
  defp valid_kind?(:named, generation, nil), do: is_integer(generation) and generation >= 0
  defp valid_kind?(_, _, _), do: false

  # A rebind replaces the grant or the retirement of an alias in the same
  # tenant. All three fences must advance.
  defp rebinds?(previous, route),
    do: overtakes?(previous, route) and epoch(previous) < route.route_epoch

  defp overtakes?(previous, route) do
    named?(previous) and named?(route) and previous.tenant_id == route.tenant_id and
      previous.rebind_generation < route.rebind_generation and
      previous.revocation_version < route.revocation_version
  end

  defp epoch(record), do: Map.get(record, :route_epoch) || 0

  # Mode :put is a write of this node, which may not rebind. Mode :rebind is an
  # admin action, and :merge a grant that a peer or the shared store accepted.
  defp admissible(route, state, mode) do
    live = get(state.table, route.route_id)
    previous = live || get(state.table, {:expired, route.route_id})
    retired = get(state.retired, route.route_id)
    rebind = mode != :put and rebinds?(previous || retired || %{}, route)
    tenant_deny = get(state.denies, {:tenant, route.tenant_id})

    cond do
      not is_integer(route.route_epoch) or route.route_epoch < 0 or
        not is_integer(route.revocation_version) or route.revocation_version < 0 ->
        {:error, :invalid_route}

      # Two aliases without an owner would look like one owner.
      named?(route) and (not is_binary(route.owner_actor_uid) or route.owner_actor_uid == "") ->
        {:error, :invalid_route}

      # Local writes never create or rebind an alias in a managed zone; merged
      # aliases from before rollout stay recorded as taken and hidden on read.
      mode != :merge and named?(route) and managed?(state, route) ->
        {:error, :forbidden}

      rebind and tenant_deny != nil and
          tenant_deny.revocation_version >= route.revocation_version ->
        {:error, :revoked}

      rebind ->
        :ok

      retired ->
        {:error, :route_id_reused}

      previous && (named?(previous) != named?(route)) ->
        {:error, :route_id_reused}

      previous &&
          (previous.tenant_id != route.tenant_id or previous.hostname != route.hostname or
             previous.owner_actor_uid != route.owner_actor_uid) ->
        {:error, :route_id_reused}

      # The same owner, but from before or after a rebind that this grant does
      # not carry in full.
      previous && Map.get(previous, :rebind_generation, 0) != route.rebind_generation ->
        {:error, :stale_route_epoch}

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

      # Only an admitted rebind gets here with a retired ID.
      if :ets.member(state.retired, route.route_id) do
        :ets.delete(state.retired, route.route_id)
        :ets.delete(state.denies, {:route, route.route_id})
      end

      # Only a live grant can carry a stream that this change must cut.
      if previous && not same_grant?(previous, route),
        do: notify(state, {:mesh_route_changed, route.route_id})

      verified(state, route.route_id)
      :ok
    end
  end

  defp persist_grant(nil, _), do: :ok

  defp persist_grant(store, route) do
    # Verification time belongs to this replica. It cannot distinguish two
    # grants at the same epoch or certify a binding after a restart.
    saved = portable(grant(%{route | owner_node: to_string(route.owner_node)}))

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
        :revocation_version,
        :route_kind,
        :rebind_generation
      ])

    :ets.insert(state.table, {{:expired, route.route_id}, fence})
    :ets.delete(state.table, route.route_id)
    notify(state, {:mesh_route_changed, route.route_id})
  end

  defp expected_binding(state, id, expected) do
    owner = expected[:expected_owner_uid]
    generation = expected[:expected_rebind_generation]
    live = previous_route(state, id)
    known = live || get(state.retired, id)

    cond do
      is_nil(known) -> :ok
      live && owner && live.owner_actor_uid != owner -> {:error, :not_found}
      generation && generation(known) != generation -> {:error, :stale_route_epoch}
      true -> :ok
    end
  end

  defp local_deny(state, kind, tenant, subject, expiry, deleted, expected \\ []) do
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

    deny = identify(state, deny, expected)
    seq = state.vector.owners[state.owner] + 1

    case install_deny(state, deny, expected) do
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

  # A retirement by this node names the kind, the tenant and the fences of the
  # route that this node knows. A later rebind needs all of them.
  defp identify(state, %{kind: :route, route_id: id} = deny, expected) do
    known = previous_route(state, id) || get(state.retired, id)
    tenant = deny.tenant_id || (known && known[:tenant_id])

    known =
      if is_nil(known) and expected[:route_kind] == :named,
        do: %{
          route_kind: :named,
          tenant_id: tenant,
          rebind_generation: expected[:expected_rebind_generation]
        },
        else: known

    if known != nil and named?(known) and known.tenant_id == tenant do
      Map.merge(deny, %{
        tenant_id: tenant,
        route_kind: :named,
        rebind_generation: generation(known),
        route_epoch: epoch(known)
      })
    else
      %{deny | tenant_id: tenant}
    end
  end

  defp identify(_, deny, _), do: deny

  defp generation(record), do: Map.get(record, :rebind_generation) || 0

  # The kind and the tenant of an ID never change, also after its retirement. An
  # ephemeral retirement may name no tenant.
  defp same_identity?(known, deny) do
    named?(known) == named?(deny) and
      (known[:tenant_id] == deny[:tenant_id] or
         (not named?(known) and (is_nil(known[:tenant_id]) or is_nil(deny[:tenant_id]))))
  end

  # Two nodes can retire an alias at one version, one of them after a rebind that
  # the other never saw. Both must then ask the next rebind for the same fences,
  # also after a restart.
  defp raise_alias_fence(state, retired, deny) do
    raised =
      Map.merge(retired, %{
        rebind_generation: generation(deny),
        route_epoch: max(epoch(retired), epoch(deny))
      })

    with :ok <- persist_deny(state.store, {:route, deny.route_id}, raised) do
      :ets.insert(state.retired, {deny.route_id, raised, stamp()})
      false
    end
  end

  # The shared store has a binding that this node does not know yet. Serve
  # nothing for the name until the next read of the store.
  defp drop_stale(state, id) do
    if route = get(state.table, id), do: expire_route(state, route)
  end

  defp install_deny(state, deny, expected \\ []) do
    key = deny_key(deny)
    previous = get(state.denies, key)
    route = if deny.kind == :route, do: previous_route(state, deny.route_id)
    retired = if deny.kind == :route, do: get(state.retired, deny.route_id)
    known = route || retired

    deny =
      if known != nil and not named?(known) and is_nil(deny[:tenant_id]),
        do: Map.put(deny, :tenant_id, known[:tenant_id]),
        else: deny

    cond do
      # Another tenant learns nothing from this refusal.
      route && deny.tenant_id != nil && route.tenant_id != deny.tenant_id ->
        false

      known && not same_identity?(known, deny) ->
        {:error, :route_id_reused}

      # The writer of this deny missed a rebind.
      known && generation(deny) < generation(known) ->
        {:error, :stale_route_epoch}

      retired && named?(retired) && retired.revocation_version >= deny.revocation_version &&
          {generation(deny), epoch(deny)} > {generation(retired), epoch(retired)} ->
        raise_alias_fence(state, retired, deny)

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

        deny =
          if known != nil and named?(known),
            do: Map.put(deny, :route_epoch, max(epoch(known), epoch(deny))),
            else: deny

        with :ok <- persist_deny(state.store, key, deny, expected) do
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
        else
          {:error, reason} = error ->
            if reason in @superseded and deny.kind == :route,
              do: drop_stale(state, deny.route_id)

            error
        end
    end
  end

  defp persist_deny(store, key, deny, expected \\ [])
  defp persist_deny(nil, _, _, _), do: :ok

  defp persist_deny(store, key, deny, expected) do
    Route.put_tombstone(key, deny, [server: store] ++ expected)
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
              {:error, reason} when reason in @superseded ->
                {false, err, Map.delete(pending, key)}

              {:error, _} ->
                {install_deny(%{state | store: nil}, deny) == true, true,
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
                      {:error, reason} when reason in @settled ->
                        {false, err, Map.delete(pending, key)}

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

    {changed, version, route_failed, prewarm, overtaken} =
      if seq >= known and not MapSet.member?(state.retired_writers, owner) do
        Enum.reduce(routes, {changed, version, false, [], []}, fn input, {c, v, err, ids, late} ->
          input =
            input
            |> grant()
            |> Map.put(:owner_incarnation, owner)
            |> Map.put_new(:owner_node, nil)
            |> Map.put_new(:seq, seq)
            |> Map.put_new_lazy(:updated_at_ms, &now/0)

          with {:ok, route} <- normalize(input, state),
               :ok <- admissible(route, state, :merge) do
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

                {true, max(v, route.revocation_version), err, ids, late}

              {:error, reason} when reason in @superseded ->
                {c, v, err, ids, late}

              {:error, _} ->
                {c, v, true, ids, late}
            end
          else
            _ -> {c, v, err, ids, if(named?(input), do: [input | late], else: late)}
          end
        end)
      else
        {changed, version, false, [], []}
      end

    state = Enum.reduce(overtaken, state, &finish_rebind/2)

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

  # A refresh on this node can raise the epoch of the old owner while a peer
  # rebinds the alias. The rebind still wins, or this node would keep the old
  # owner. Publish it again under the next epoch, so that all peers take it.
  defp finish_rebind(route, state) do
    route = Map.merge(@defaults, route)
    previous = previous_route(state, route.route_id) || get(state.retired, route.route_id)

    if previous != nil and overtakes?(previous, route) and
         route.route_epoch <= epoch(previous) do
      {_, state} =
        put_route_state(%{route | route_epoch: epoch(previous) + 1}, nil, state, :rebind)

      state
    else
      state
    end
  end

  defp newer_deny(existing, incoming) do
    chosen =
      if {incoming.revocation_version, incoming.expires_at_ms} >=
           {existing.revocation_version, existing.expires_at_ms},
         do: incoming,
         else: existing

    cond do
      existing.kind == :principal and incoming.kind == :principal ->
        %{chosen | expires_at_ms: max(existing.expires_at_ms, incoming.expires_at_ms)}

      named?(existing) and named?(incoming) and existing.tenant_id == incoming.tenant_id ->
        # Both retired this alias. The next rebind must pass both.
        Map.merge(chosen, %{
          rebind_generation: max(generation(existing), generation(incoming)),
          route_epoch: max(epoch(existing), epoch(incoming))
        })

      true ->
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
          {:error, reason} when reason in @settled -> acc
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

  defp verified(state, id), do: Enum.each(state.watchers, &send(&1, {:mesh_route_verified, id}))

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
        known = Map.merge(known, %{@incremental => true, @endpoint_freshness => true})
        send(peer, {:pull, self(), known, ref})
        put_in(state.pulls[peer], {ref, started})
    end
  end

  defp sync_store(state), do: state |> load_store() |> elem(1)

  # Returns the stored routes and the state after the merge of the store.
  defp load_store(%{store: nil} = state), do: {[], state}
  defp load_store(%{clustered: true, shared_store: false} = state), do: {[], state}

  defp load_store(state) do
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

        {saved.routes, %{replay | store: state.store, fresh_at: fresh_at}}

      _ ->
        {[], state}
    end
  catch
    :exit, _ -> {[], state}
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
            answered: Map.delete(state.answered, peer),
            freshness_peers: MapSet.delete(state.freshness_peers, peer)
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
        freshness_peers: MapSet.delete(state.freshness_peers, peer),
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
      all_routes(state.table)
      |> Enum.filter(&(&1.owner_incarnation == state.owner and (is_nil(since) or &1.seq > from)))
      |> Enum.map(&portable/1)
      |> Enum.chunk_every(256)
      |> Enum.each(&send(peer, {:delta, state.owner, seq, &1, []}))
    end

    send(peer, {:complete, self(), state.owner, ref})

    answered =
      if incremental and is_map_key(state.peers, peer),
        do: Map.put(state.answered, peer, stamp),
        else: state.answered

    freshness_peers =
      if is_map_key(known, @endpoint_freshness) and is_map_key(state.peers, peer),
        do: MapSet.put(state.freshness_peers, peer),
        else: state.freshness_peers

    {:noreply, %{state | answered: answered, freshness_peers: freshness_peers}}
  end

  # A peer checked the endpoint of a grant. Use its result only for the same
  # grant, and only after this node made its own first check. Never send it on.
  def handle_info({:endpoint_verified, id, epoch, activation, runtime_ref, url, age_ms}, state) do
    with true <- state.endpoint_ttl_ms > 0 and is_binary(id),
         true <- is_integer(age_ms) and age_ms >= 0,
         true <- age_ms < state.endpoint_ttl_ms + state.swr_ms,
         %{
           parked: false,
           route_epoch: ^epoch,
           activation_id: ^activation,
           runtime_ref: ^runtime_ref,
           upstream_url: ^url,
           endpoint_verified_at_ms: known
         } = current
         when is_integer(known) and known > 0 <- get(state.table, id),
         true <- http_url?(url),
         false <- denied?(state.denies, current.tenant_id, id, nil, current),
         false <- checking?(state, id),
         time when time > known <- now() - age_ms do
      :ets.insert(state.table, {id, %{current | endpoint_verified_at_ms: time}})
      verified(state, id)
    end

    {:noreply, state}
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
        {:noreply,
         %{
           state
           | subscribers: Map.delete(state.subscribers, pid),
             watchers: MapSet.delete(state.watchers, pid)
         }}

      true ->
        {:noreply, state}
    end
  end
end
