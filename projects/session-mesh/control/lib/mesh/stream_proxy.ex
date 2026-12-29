defmodule Mesh.StreamProxy do
  @moduledoc """
  Owns the lease and admission registry. Each Bandit request process owns
  exactly one Mint socket. Killing that process interrupts both directions,
  even while blocked reading an upload or writing to a slow client.

  Single-use grants live in a public ETS table with the name of the server, so
  no request waits for this process to store or take one. Each grant carries
  the lease epoch, a unique reference. An expiry or a restart makes a new epoch
  and thus ends all older grants. A request finds the table by name once and
  then uses its identifier, so it cannot write to the table of a later proxy.

  A request also registers and removes its own stream in public tables, so it
  does not wait while this process reads all streams. Each side writes before it
  reads, so a change that the request misses always finds the row:

      request:  insert the row  ->  read lease, grant, denials and policy
      change:   write one of these  ->  this process scans the rows and cuts

  The request reads the lease epoch before the insert too, and only the same
  epoch admits it. All its tables belong to one proxy incarnation, so the lease
  of a successor never admits a row that ended with its predecessor.

  The process that takes the row out ends the stream. The request takes it at
  its end, or this process takes it and kills the request. Thus a kill never
  reaches a request process that already serves the next request.
  """
  use GenServer
  import Plug.Conn
  alias Mesh.{Policy, Principal, RouteSync, UpstreamPool, UpstreamTls}
  alias Mesh.Ingress.{Browser, EnvoyControl, ExtAuthz, Headers}
  alias ThousandIsland.Socket
  alias Mint.HTTP
  require Mint.HTTP

  @hop ~w(connection keep-alive proxy-authenticate proxy-authorization te trailer transfer-encoding upgrade content-length)
  @handoff_ms 5_000
  @lookup_ms 5_000
  @recheck_ms 1_000
  # Errors that a connection gives when the server closed it while it was idle.
  @stale [:closed, :econnreset, :epipe, :enotconn, :etimedout]

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  def renew_lease(server \\ __MODULE__) do
    {proxy, sync} = GenServer.call(server, :authority)
    fresh_at = RouteSync.authority_time(route_sync: sync)
    GenServer.call(proxy, {:renew, fresh_at})
  catch
    :exit, _ -> :expired
  end

  def expire_lease(server \\ __MODULE__), do: GenServer.call(server, :expire)
  def lease_valid?(server \\ __MODULE__), do: GenServer.call(server, :valid)
  def active_stream_count(server \\ __MODULE__), do: GenServer.call(server, :count)

  # The opaque handle is minted by Headers for each successful check. A
  # forged route header alone must never grant access to the proxy listener.
  def grant(request, decision, opts) do
    [handle] = Headers.values(decision.set_headers, "x-mesh-charge-handle")
    grant = {request.host, request.method, request.path, decision.route, decision.principal}
    put_grant(server(opts), handle, grant)
  end

  def challenge(request, response, opts) do
    handle = Base.url_encode64(:crypto.strong_rand_bytes(24), padding: false)
    grant = {request.host, request.method, request.path, :deny, response}
    with :ok <- put_grant(server(opts), handle, grant), do: {:ok, handle}
  end

  def take_grant(conn, opts) do
    with [handle] <- get_req_header(conn, "x-mesh-charge-handle"),
         {host, method, path, route, result} <- pop_grant(server(opts), handle),
         true <- {host, method, path} == {conn.host, conn.method, conn.request_path} do
      authorized(conn, route, result, opts)
    else
      _ -> :error
    end
  end

  defp put_grant(server, handle, grant) do
    with {_, _} = lease <- open_lease(server) do
      store_grant(lease, handle, grant)
    else
      nil -> :expired
    end
  end

  # The table and the epoch of one proxy incarnation, for one write.
  @doc false
  def open_lease(server) do
    table = grants(server)
    if epoch = epoch(table), do: {table, epoch}
  rescue
    ArgumentError -> unavailable(server)
  end

  @doc false
  def store_grant({table, epoch}, handle, grant) do
    :ets.insert(table, {handle, grant, epoch, now() + @handoff_ms})
    :ok
  rescue
    # The proxy of this lease has ended, and its table with it.
    ArgumentError -> :expired
  end

  # The take is atomic, so only one request can use a grant. Read the lease
  # after it: an expiry in between has made a new epoch.
  defp pop_grant(server, handle) do
    table = grants(server)

    with [{_, grant, epoch, deadline}] <- :ets.take(table, handle),
         ^epoch <- epoch(table),
         true <- now() < deadline do
      grant
    else
      _ -> nil
    end
  rescue
    ArgumentError -> unavailable(server)
  end

  defp grants(server) do
    case :ets.whereis(server) do
      :undefined -> unavailable(server)
      table -> table
    end
  end

  # The epoch and the deadline share one row, so a reader sees both or neither.
  defp epoch(table) do
    case :ets.lookup(table, :lease) do
      [{:lease, epoch, deadline}] when is_integer(deadline) ->
        if now() < deadline, do: epoch

      _ ->
        nil
    end
  end

  defp unavailable(server), do: exit({:noproc, {__MODULE__, :lease, [server]}})

  @doc """
  Finds the open stream whose upstream request carried this charge handle, on
  this node or a connected one. Returns promptly on the first matching peer so
  a slow peer cannot stall admission. A handle ends with its stream. With the
  opt-in `envoy_module`, the stream can also be in the Envoy of that node.
  """
  @spec lookup_charge_handle(String.t(), keyword()) :: {:ok, map()} | :error
  def lookup_charge_handle(handle, opts \\ []) do
    name = server(opts)

    with :error <- local_charge_handle(handle, name) do
      remote_charge_handle(handle, name, Node.list())
    end
  end

  defp remote_charge_handle(_handle, _name, []), do: :error

  defp remote_charge_handle(handle, name, peers) do
    caller = self()
    tag = make_ref()

    pids =
      for peer <- peers do
        spawn(fn ->
          reply =
            try do
              :erpc.call(peer, __MODULE__, :local_charge_handle, [handle, name], @lookup_ms)
            catch
              _, _ -> :error
            end

          send(caller, {tag, reply})
        end)
      end

    try do
      await_first_handle(tag, length(pids), System.monotonic_time(:millisecond) + @lookup_ms)
    after
      Enum.each(pids, &Process.exit(&1, :kill))
    end
  end

  defp await_first_handle(_tag, 0, _deadline), do: :error

  defp await_first_handle(tag, pending, deadline) do
    remaining = max(deadline - System.monotonic_time(:millisecond), 0)

    receive do
      {^tag, {:ok, stream}} -> {:ok, stream}
      {^tag, _} -> await_first_handle(tag, pending - 1, deadline)
    after
      remaining -> :error
    end
  end

  @doc false
  def local_charge_handle(handle, server) do
    with :error <- GenServer.call(server, {:charge_handle, handle}, @lookup_ms),
         control when control != nil <- registry(server).envoy_control do
      EnvoyControl.lookup_charge_handle(handle, envoy_control: control)
    else
      nil -> :error
      found -> found
    end
  catch
    :exit, _ -> :error
  end

  defp authorized(_, :deny, response, _), do: {:deny, response}

  # Envoy joins separate Cookie fields with a comma for ext_authz, which hides a
  # second mesh cookie there. This listener gets the original fields (MESH-5).
  defp authorized(conn, route, principal, opts) do
    with [id] when id == route.route_id <- get_req_header(conn, "x-mesh-route-id"),
         {:ok, _} <- Browser.extract_mesh_cookie(conn.req_headers),
         {:ok, current} <- RouteSync.lookup_route(id, opts),
         true <- RouteSync.same_grant?(current, route),
         {:ok, verified} <- ensure_endpoint(current, opts),
         true <- RouteSync.same_grant?(verified, route),
         {:ok, headers} <- Headers.sanitize_request(conn.req_headers, verified, principal, opts) do
      {:ok, Map.merge(headers, %{route: verified, principal: principal})}
    else
      _ -> :error
    end
  end

  defp ensure_endpoint(route, opts) do
    cond do
      RouteSync.endpoint_current?(route, opts) ->
        {:ok, route}

      RouteSync.endpoint_stale_revalidatable?(route, opts) ->
        RouteSync.refresh_endpoint_async(route, opts)
        {:ok, route}

      true ->
        RouteSync.ensure_endpoint(route, opts)
    end
  end

  defp server(opts), do: opts[:stream_proxy] || __MODULE__
  defp now, do: System.monotonic_time(:millisecond)
  defp wall_time, do: System.system_time(:millisecond)

  @impl true
  def init(opts) do
    Process.flag(:trap_exit, true)

    opts =
      Keyword.merge(opts,
        route_sync: opts[:route_sync] || RouteSync,
        route_table: opts[:route_table] || :mesh_route_sync,
        table: opts[:policy_table] || opts[:table] || :mesh_policy_store
      )

    sync = GenServer.whereis(opts[:route_sync])
    ref = Process.monitor(sync)
    :ok = RouteSync.subscribe(self(), opts)
    ttl = opts[:lease_ttl_ms] || 20_000

    handler = {__MODULE__, opts[:name] || self()}
    :telemetry.detach(handler)
    :ok = :telemetry.attach(handler, [:mesh, :policy, :reload], &__MODULE__.on_policy/4, self())

    name = opts[:name] || __MODULE__
    table_opts = [:named_table, :public, read_concurrency: true, write_concurrency: true]
    # The name would lead a request to the table of a successor. The identifier
    # ends with this process.
    grants = name |> :ets.new(table_opts) |> :ets.whereis()

    Process.send_after(self(), :discard, @handoff_ms)

    registry = %{
      proxy: self(),
      grants: grants,
      # {stream ID, stream, policy version of its last check}
      streams: :ets.new(:active_streams, [:public, write_concurrency: true]),
      # Charge handle that the upstream received => stream ID.
      handles: :ets.new(:stream_charge_handles, [:public, write_concurrency: true]),
      # {route ID, stream ID}, so a route change reads only its own streams.
      routes: :ets.new(:stream_routes, [:public, :ordered_set]),
      # The process that knows the streams inside Envoy, if there is one.
      envoy_control: opts[:envoy_control],
      opts: Keyword.take(opts, [:route_table, :table])
    }

    :ets.insert(grants, {:registry, registry})

    state = %{
      handler: handler,
      authority: sync,
      disabled: false,
      cuts: :ets.new(:terminating_streams, [:private]),
      # Stream ID => monitor, expiry timer and index keys of its request.
      watched: %{},
      registry: registry,
      grants: grants,
      epoch: make_ref(),
      recheck: nil,
      sync: ref,
      ttl: ttl,
      deadline: nil,
      timer: nil,
      opts: opts
    }

    if opts[:auto_renew], do: heartbeat(self(), sync, opts, ttl)
    {:ok, renew(state, RouteSync.authority_time(opts))}
  end

  @impl true
  def terminate(_, state) do
    :telemetry.detach(state.handler)
    expire(state)
    :ok
  end

  @doc false
  def on_policy(_, _, metadata, proxy) do
    if metadata[:result] == :ok, do: send(proxy, {:policy_reload, wall_time()})
  end

  # A blocked control plane cannot stall expiry in this GenServer. The
  # heartbeat belongs to this specific subscription and dies with it.
  @doc false
  def heartbeat(proxy, sync, opts, ttl) do
    spawn_link(fn ->
      ref = Process.monitor(proxy)
      beat(proxy, sync, opts, max(div(ttl, 3), 1), ref)
    end)
  end

  defp beat(proxy, sync, opts, interval, ref) do
    receive do
      {:DOWN, ^ref, _, _, _} -> :ok
    after
      interval ->
        started = now()
        try do
          fresh_at = RouteSync.authority_time(opts)
          if Process.alive?(sync), do: GenServer.cast(proxy, {:heartbeat, min(started, fresh_at)})
        catch
          :exit, _ -> :ok
        end

        beat(proxy, sync, opts, interval, ref)
    end
  end

  @impl true
  def handle_cast({:watch, id, stream}, state), do: {:noreply, watch(state, id, stream)}
  def handle_cast({:unwatch, id}, state), do: {:noreply, unwatch(state, id)}

  def handle_cast({:heartbeat, fresh_at}, state) do
    if state.disabled,
      do: {:noreply, state},
      else: {:noreply, renew(state, fresh_at)}
  end

  @impl true
  def handle_call(:authority, _, state), do: {:reply, {self(), state.authority}, state}

  def handle_call({:renew, fresh_at}, _, state) do
    state = renew(%{state | disabled: false}, fresh_at)
    {:reply, if(valid?(state), do: :ok, else: :expired), state}
  end

  def handle_call(:expire, _, state), do: {:reply, :ok, expire(%{state | disabled: true})}
  def handle_call(:valid, _, state), do: {:reply, valid?(state), state}
  def handle_call(:count, _, state), do: {:reply, :ets.info(state.registry.streams, :size), state}

  # Revocations arrive in the same mailbox, so a lookup after one misses.
  # Revalidate current route/policy ownership before returning the handle.
  def handle_call({:charge_handle, handle}, _, state) do
    # The request writes and removes its rows itself, and its DOWN can wait
    # behind this call. Check the rows last, and then that its process lives.
    reply =
      with {:ok, id, stream} <- open_handle(state.registry, handle),
           true <- stream.expires_at_ms > wall_time(),
           true <- allowed?(stream.route, stream.principal, state.opts),
           {:ok, ^id, _} <- open_handle(state.registry, handle),
           true <- Process.alive?(stream.pid),
           true <- valid?(state) do
        {:ok, %{principal: stream.principal, route: stream.route, stream_id: id}}
      else
        _ -> :error
      end

    {:reply, reply, state}
  end

  # The same registration for a caller that does not run `proxy_conn/3`.
  def handle_call({:open, route, principal}, from, state),
    do: handle_call({:open, route, principal, nil, nil}, from, state)

  def handle_call({:open, route, principal, downstream, charge_handle}, {pid, _}, state) do
    id = make_ref()
    stream = stream(pid, route, principal, downstream, charge_handle)
    version = Policy.version(state.registry.opts)
    state = watch(state, id, stream)

    epoch = epoch(state.registry.grants)
    insert(state.registry, id, stream, version)

    case admit(state.registry, epoch, stream) do
      :ok ->
        {:reply, {:ok, id}, state}

      refused ->
        forget(state.registry, id)
        {:reply, refused, unwatch(state, id)}
    end
  end

  def handle_call({:close, id}, _, state) do
    forget(state.registry, id)
    {:reply, :ok, unwatch(state, id)}
  end

  @impl true
  def handle_info({:DOWN, ref, _, _, _}, %{sync: ref} = state) do
    {:stop, :shutdown, expire(state)}
  end

  def handle_info({{:stream_down, id}, _, _, _, _}, state) do
    forget(state.registry, id)
    # The process can end after it wrote the index rows and before its own row.
    forget_index(state.registry, id, state.watched[id])

    case :ets.take(state.cuts, id) do
      [{_, reason, started}] ->
        :telemetry.execute(
          [:mesh, :stream_proxy, :revocation],
          %{count: 1, cut_ms: max(wall_time() - started, 0)},
          %{reason: reason, metrics_table: state.opts[:metrics_table]}
        )

      [] ->
        :ok
    end

    {:noreply, unwatch(state, id)}
  end

  def handle_info({:mesh_tombstone, deny}, state) do
    streams =
      if deny.kind == :route,
        do: route_streams(state, deny.route_id),
        else: :ets.tab2list(state.registry.streams)

    for {id, stream, _} <- streams, matches?(deny, stream) do
      kill(state, id, deny[:reason] || deny.kind, deny[:emitted_at_ms] || wall_time())
    end

    {:noreply, state}
  end

  def handle_info({:policy_reload, started}, state) do
    recheck(state, :ets.tab2list(state.registry.streams), started)
    {:noreply, state}
  end

  # RouteSync names each live grant that it replaced or removed.
  def handle_info({:mesh_route_changed, route_id}, state) do
    recheck(state, route_streams(state, route_id), wall_time())
    {:noreply, state}
  end

  # The vector also moves for changes that touch no open stream. One full
  # recheck then covers all the updates of the next second.
  def handle_info({:mesh_route_update, _}, %{recheck: nil} = state),
    do: {:noreply, %{state | recheck: Process.send_after(self(), :recheck, @recheck_ms)}}

  def handle_info(:recheck, state) do
    recheck(state, :ets.tab2list(state.registry.streams), wall_time())
    {:noreply, %{state | recheck: nil}}
  end

  def handle_info({:credential, id}, state) do
    case state.watched[id] do
      nil ->
        {:noreply, state}

      %{expires_at_ms: expiry} ->
        if expiry <= wall_time() do
          kill(state, id, :expired, expiry)
          {:noreply, state}
        else
          {:noreply, put_in(state.watched[id].timer, expiry_timer(id, expiry))}
        end
    end
  end

  def handle_info({:timeout, timer, :lease}, %{timer: timer} = state),
    do: {:noreply, expire(state)}

  # A take checks the deadline itself. This only frees the memory of grants
  # that no request came back for.
  def handle_info(:discard, state) do
    Process.send_after(self(), :discard, @handoff_ms)
    :ets.select_delete(state.grants, [{{:_, :_, :_, :"$1"}, [{:"=<", :"$1", now()}], [true]}])
    {:noreply, state}
  end

  def handle_info(_, state), do: {:noreply, state}

  defp valid?(state), do: state.deadline != nil and now() < state.deadline

  defp renew(state, fresh_at) do
    deadline = fresh_at + state.ttl
    state = if state.deadline && not valid?(state), do: expire(state), else: state

    cond do
      deadline <= now() -> expire(state)
      state.deadline && deadline <= state.deadline -> state
      true ->
        if state.timer, do: Process.cancel_timer(state.timer)
        timer = :erlang.start_timer(max(0, deadline - now()), self(), :lease)
        :ets.insert(state.grants, {:lease, state.epoch, deadline})
        %{state | deadline: deadline, timer: timer}
    end
  end

  defp expire(state) do
    # Close the lease for concurrent readers before the first cut.
    epoch = make_ref()
    :ets.insert(state.grants, {:lease, epoch, nil})
    :ets.select_delete(state.grants, [{{:_, :_, :_, :_}, [], [true]}])

    if state.timer, do: Process.cancel_timer(state.timer)
    overdue = if state.deadline, do: max(now() - state.deadline, 0), else: 0
    started = wall_time() - overdue

    for {id, _, _} <- :ets.tab2list(state.registry.streams) do
      kill(state, id, :lease_expired, started)
    end

    %{state | deadline: nil, timer: nil, epoch: epoch}
  end

  # A writer that did not know the route retires its ID without a tenant. A
  # route ID is never used again, so the ID alone is enough.
  defp matches?(%{kind: :route, tenant_id: nil, route_id: id}, stream), do: stream.route_id == id

  defp matches?(%{tenant_id: tenant}, %{principal: %{tenant_id: other}}) when tenant != other,
    do: false

  defp matches?(%{kind: :tenant}, _), do: true
  defp matches?(%{kind: :route, route_id: id}, stream), do: stream.route_id == id
  defp matches?(%{kind: :principal, actor_uid: uid}, stream),
    do: Principal.actor_uid(stream.principal) == uid

  defp expiry_timer(id, expiry) do
    # Recheck long credentials against wall time even after a clock adjustment.
    Process.send_after(self(), {:credential, id}, min(60_000, max(0, expiry - wall_time())))
  end

  @doc false
  def allowed?(route, principal, opts),
    do: ExtAuthz.audience?(route, principal) and permitted?(route, principal, opts)

  # Everything except the audience, which needs the groups of the principal.
  @doc false
  def permitted?(route, principal, opts) do
    target = %{tenant_id: route.tenant_id, zone: route.owner_zone}

    not route.parked and RouteSync.http_url?(route.upstream_url) and
      current_grant?(route, opts) and
      not RouteSync.revoked?(route.tenant_id, route.route_id, Principal.actor_uid(principal), opts) and
      Policy.authorize(principal, target, :discover, opts) == :allow and
      Policy.authorize(principal, target, :route, opts) == :allow
  end

  defp current_grant?(route, opts) do
    case RouteSync.lookup_route(route.route_id, opts) do
      {:ok, current} -> RouteSync.same_grant?(route, current)
      _ -> false
    end
  end

  defp route_streams(state, route_id) do
    for id <- :ets.select(state.registry.routes, [{{{route_id, :"$1"}}, [], [:"$1"]}]),
        entry <- :ets.lookup(state.registry.streams, id),
        do: entry
  end

  defp open_handle(registry, handle) do
    with [{_, id}] <- :ets.lookup(registry.handles, handle),
         [{_, stream, _}] <- :ets.lookup(registry.streams, id),
         do: {:ok, id, stream}
  end

  defp recheck(state, streams, started) do
    version = Policy.version(state.opts)

    for {id, stream, checked} <- streams do
      case RouteSync.lookup_route(stream.route_id, state.opts) do
        {:ok, route} ->
          cond do
            route.route_epoch != stream.route_epoch or route.activation_id != stream.activation_id or
                route[:runtime_ref] != stream.runtime_ref or
                route.upstream_url != stream.upstream_url ->
              kill(state, id, :revoked, route[:updated_at_ms] || started)

            stream.expires_at_ms <= wall_time() ->
              kill(state, id, :expired, stream.expires_at_ms)

            version == checked ->
              :ok

            allowed?(route, stream.principal, state.opts) ->
              # Never bring back a row that the request took out in the meantime.
              :ets.update_element(state.registry.streams, id, {3, version})

            true ->
              kill(state, id, :revoked, started)
          end

        _ ->
          kill(state, id, :revoked, started)
      end
    end
  end

  defp kill(state, id, reason, started) do
    # Without the row the request has ended, and its process can be in another one.
    if stream = forget(state.registry, id) do
      # Only :kill interrupts blocked socket I/O. Observe DOWN before recording latency.
      :ets.insert(state.cuts, {id, reason, started})
      Process.exit(stream.pid, :kill)
      reset_stream(stream.downstream)
    end
  end

  # The take is atomic, so exactly one process gets the stream.
  defp forget(registry, id) do
    case :ets.take(registry.streams, id) do
      [{_, stream, _}] ->
        forget_index(registry, id, stream)
        stream

      [] ->
        nil
    end
  end

  defp forget_index(registry, id, stream) do
    :ets.delete(registry.routes, {stream.route_id, id})
    :ets.delete(registry.handles, stream.charge_handle)
  end

  defp watch(state, id, stream) do
    entry =
      stream
      |> Map.take([:expires_at_ms, :route_id, :charge_handle])
      |> Map.put(:monitor, Process.monitor(stream.pid, tag: {:stream_down, id}))
      |> Map.put(:timer, expiry_timer(id, stream.expires_at_ms))

    put_in(state.watched[id], entry)
  end

  defp unwatch(state, id) do
    case pop_in(state.watched[id]) do
      {%{monitor: monitor, timer: timer}, state} ->
        Process.demonitor(monitor, [:flush])
        Process.cancel_timer(timer)
        state

      {nil, state} ->
        state
    end
  end

  @doc false
  def stream(pid, route, principal, downstream, charge_handle) do
    %{
      pid: pid,
      downstream: downstream,
      principal: principal,
      charge_handle: charge_handle,
      route: route,
      route_id: route.route_id,
      route_epoch: route.route_epoch,
      activation_id: route.activation_id,
      runtime_ref: route[:runtime_ref],
      upstream_url: route.upstream_url,
      expires_at_ms: DateTime.to_unix(principal.expires_at, :millisecond)
    }
  end

  # The caller reads the policy version before, so a concurrent reload cannot
  # mark a decision taken on the old snapshot as already rechecked. The row of
  # the stream comes last, so whoever takes it finds the index rows too.
  defp insert(registry, id, stream, version) do
    :ets.insert(registry.routes, {{stream.route_id, id}})
    if stream.charge_handle, do: :ets.insert(registry.handles, {stream.charge_handle, id})
    :ets.insert(registry.streams, {id, stream, version})
  end

  # Runs after the insert. `epoch` is the lease from before it. After a refusal
  # the caller takes the row out.
  defp admit(registry, epoch, stream) do
    cond do
      is_nil(epoch) or epoch(registry.grants) != epoch -> :expired
      not allowed?(stream.route, stream.principal, registry.opts) -> :revoked
      true -> :ok
    end
  end

  # The two halves of one admission. They are apart so that a test can end the
  # proxy between them.
  @doc false
  def register_stream(server, stream) do
    registry = registry(server)
    version = Policy.version(registry.opts)
    monitor = Process.monitor(registry.proxy)
    id = make_ref()
    # The proxy watches this process before the row exists, so no row can stay
    # behind after a kill.
    watched = Map.take(stream, [:pid, :expires_at_ms, :route_id, :charge_handle])
    GenServer.cast(registry.proxy, {:watch, id, watched})
    open = {registry, id, monitor}

    epoch =
      guarded(open, fn ->
        epoch = epoch(registry.grants)
        insert(registry, id, stream, version)
        epoch
      end)

    {open, epoch}
  end

  @doc false
  def admit_stream({{registry, _, _} = open, epoch}, stream) do
    case guarded(open, fn -> admit(registry, epoch, stream) end) do
      :ok ->
        {:ok, open}

      refused ->
        abandon_stream(open)
        refused || :expired
    end
  end

  # The tables end with the proxy, and nil admits nothing. After any other
  # failure no row may stay with a process that goes on to other requests.
  defp guarded(open, fun) do
    fun.()
  catch
    :error, :badarg ->
      nil

    kind, reason ->
      abandon_stream(open)
      :erlang.raise(kind, reason, __STACKTRACE__)
  end

  defp registry(server) do
    :ets.lookup_element(grants(server), :registry, 2)
  rescue
    ArgumentError -> unavailable(server)
  end

  defp close_stream({registry, _, monitor} = open) do
    unless release(open) do
      # The proxy took the row, so its kill is on the way.
      receive do
        {:DOWN, ^monitor, _, _, _} -> unavailable(registry.proxy)
      end
    end

    :ok
  rescue
    # The proxy ended, and its tables with it.
    ArgumentError -> unavailable(registry.proxy)
  end

  # Ends a stream that was not admitted. If the proxy took the row or ended, its
  # kill can still be on the way. It comes before the DOWN of the same process,
  # so it cannot reach a later request.
  defp abandon_stream({_, _, monitor} = open) do
    released =
      try do
        release(open)
      rescue
        ArgumentError -> false
      end

    unless released do
      receive do
        {:DOWN, ^monitor, _, _, _} -> :ok
      end
    end
  end

  defp release({registry, id, monitor}) do
    if forget(registry, id) do
      GenServer.cast(registry.proxy, {:unwatch, id})
      Process.demonitor(monitor, [:flush])
    end
  end

  def proxy_conn(conn, %{route: route, principal: principal} = decision, opts) do
    # sanitize_request/4 makes a new handle each time, so the handle of the grant
    # is a different one. Register the handle that the upstream receives.
    [handle] = Headers.values(decision.forwarded_headers, "x-mesh-charge-handle")
    stream = stream(self(), route, principal, downstream(conn), handle)

    case opts |> server() |> register_stream(stream) |> admit_stream(stream) do
      {:ok, {_, _, monitor} = open} ->
        result =
          try do
            forward(conn, decision, monitor, opts)
          after
            close_stream(open)
          end

        # Unregister before writing a complete response so a route update right
        # after the client reads it cannot kill a reused keep-alive handler.
        case result do
          {:respond, resp_conn, status, body} -> send_resp(resp_conn, status, body)
          resp_conn -> resp_conn
        end

      :expired ->
        send_resp(conn, 503, "lease expired")

      :revoked ->
        send_resp(conn, 404, "not found")
    end
  end

  defp forward(conn, %{route: route, forwarded_headers: headers} = decision, monitor, opts) do
    uri = URI.parse(route.upstream_url)
    grpc = Mesh.Ingress.WakeGate.classify(conn.method, headers) == :grpc

    protocols =
      cond do
        websocket?(conn) -> [:http1]
        grpc or route[:upstream_protocol] == :http2 or route[:http2] == true -> [:http2]
        uri.scheme == "https" -> [:http2, :http1]
        true -> [:http1]
      end

    with scheme when scheme in [:http, :https] <-
           %{"http" => :http, "https" => :https}[uri.scheme],
         {:ok, target} <- target_header(route, opts),
         {:ok, tls} <- UpstreamTls.transport_opts(uri, ingress_option(opts, :upstream_tls)) do
      connect_opts =
        [
          protocols: protocols,
          transport_opts: [timeout: 5_000, nodelay: true] ++ tls
        ] ++ if(:http2 in protocols, do: connect_hostname(route), else: [])

      connect = fn -> HTTP.connect(scheme, uri.host, uri.port, connect_opts) end

      exchange = fn http, reused ->
        path = String.trim_trailing(uri.path || "", "/") <> conn.request_path
        path = if conn.query_string == "", do: path, else: path <> "?" <> conn.query_string

        host = if HTTP.protocol(http) == :http1, do: host_header(route, conn, opts), else: []

        request_headers =
          Enum.reject(upstream_headers(decision), fn {key, _} ->
            key = String.downcase(key, :ascii)
            key in ["host", "expect"] or List.keymember?(target, key, 0)
          end) ++ host ++ target

        request_headers =
          cond do
            websocket?(conn) -> upgrade_headers() ++ request_headers
            HTTP.protocol(http) == :http2 and (grpc or "trailers" in Headers.values(headers, "te")) ->
              [{"te", "trailers"} | request_headers]
            true -> request_headers
          end

        body = if body?(conn), do: :stream

        case HTTP.request(http, conn.method, path, request_headers, body) do
          {:ok, http, ref} ->
            transfer = %{
              ref: ref,
              upload: body,
              pending: "",
              status: nil,
              route: route,
              monitor: monitor,
              opts: opts,
              reused: reused
            }

            relay(http, conn, transfer)

          {:error, _, %Mint.TransportError{reason: reason}} when reused and reason in @stale ->
            :stale

          # Mint refused the request itself. A new connection changes nothing.
          _ ->
            {:respond, conn, 502, "upstream failed"}
        end
      end

      # Hand a request to the upstream once. The one exception is a GET or HEAD
      # that found its idle connection already closed.
      pool = pool_key(conn, uri, protocols, decision, tls)
      idle = pool && UpstreamPool.checkout(pool_server(opts), pool)

      case idle && run(idle, pool, opts, &exchange.(&1, true)) do
        result when result in [nil, :stale] ->
          case connect.() do
            {:ok, http} -> run(http, pool, opts, &exchange.(&1, false))
            _ -> {:respond, conn, 502, "upstream unavailable"}
          end

        result ->
          result
      end
    else
      _ -> {:respond, conn, 502, "upstream unavailable"}
    end
  end

  # Set Mint's HTTP/2 :authority to the canonical public route hostname so
  # upstream sandboxes see their own host rather than the internal router.
  # UpstreamTls pins TLS SNI separately to the router's own server_name/host.
  defp connect_hostname(%{hostname: host}) when is_binary(host) and host != "",
    do: [hostname: host]

  defp connect_hostname(_), do: []

  # Preserve the canonical public route hostname on HTTP/1.1 so upstream
  # verify same-origin writes (Origin vs Host) instead of seeing the internal
  # router service address. Never forward raw client Host bytes.
  defp host_header(%{hostname: host}, conn, opts) when is_binary(host) and host != "" do
    if ingress_option(opts, :local_dev_only) do
      case get_req_header(conn, "host") do
        [authority] ->
          case String.split(authority, ":", parts: 2) do
            [_, port_str] ->
              case Integer.parse(port_str) do
                {port, ""} when port in 1..65_535 ->
                  default = if conn.scheme == :https, do: 443, else: 80
                  if port == default, do: [{"host", host}], else: [{"host", "#{host}:#{port}"}]

                _ ->
                  [{"host", host}]
              end

            _ ->
              [{"host", host}]
          end

        _ ->
          [{"host", host}]
      end
    else
      [{"host", host}]
    end
  end

  defp host_header(_, _, _), do: []

  defp run(http, pool, opts, exchange) do
    case exchange.(http) do
      {:done, http, result} when pool != nil ->
        UpstreamPool.checkin(pool_server(opts), pool, http)
        result

      {:done, _, result} ->
        HTTP.close(http)
        result

      result ->
        HTTP.close(http)
        result
    end
  catch
    kind, reason ->
      HTTP.close(http)
      :erlang.raise(kind, reason, __STACKTRACE__)
  end

  defp pool_server(opts), do: opts[:upstream_pool] || UpstreamPool

  # Only a safe request without a body may use an idle connection: it can go
  # out again if the server closed that connection first. TLS connects anew,
  # because each handshake reads the rotated files.
  #
  # A server can tie state to a connection, so two callers never share one. A
  # route without an activation cannot tell the old sandbox from its successor.
  defp pool_key(conn, %{scheme: "http"} = uri, [:http1], %{route: route} = decision, tls)
       when conn.method in ~w(GET HEAD) and is_binary(route.activation_id) do
    unless String.trim(route.activation_id) == "" or body?(conn) or websocket?(conn) do
      caller = decision.principal

      %{
        caller:
          {caller.tenant_id, caller.zone, caller.actor_id, Principal.actor_uid(caller),
           caller.runtime_binding},
        target:
          {route.tenant_id, route.owner_actor_uid, route.activation_id, route[:runtime_ref]},
        address: {uri.scheme, uri.host, uri.port, tls}
      }
    end
  end

  defp pool_key(_, _, _, _, _), do: nil

  defp body?(conn) do
    conn.method in ~w(POST PUT PATCH DELETE) or
      get_req_header(conn, "content-length") != [] or
      get_req_header(conn, "transfer-encoding") != []
  end
  # A shared upstream router selects the actor by this header. Only the
  # runtime's own binding may supply it, so a route without one is refused.
  defp target_header(route, opts) do
    case {ingress_option(opts, :upstream_target_header), route[:runtime_ref]} do
      {nil, _} ->
        {:ok, []}

      {name, ref} when is_binary(ref) ->
        if Regex.match?(~r/\A[\x21-\x7e]+\z/, ref),
          do: {:ok, [{String.downcase(name, :ascii), ref}]},
          else: {:error, :invalid_runtime_ref}

      _ ->
        {:error, :missing_runtime_ref}
    end
  end

  defp ingress_option(opts, key) do
    Keyword.get_lazy(opts, key, fn -> opts[:config] && opts[:config].wedges.ingress[key] end)
  end

  # Bandit requires the stream owner to perform both reads and writes. Read
  # one HTTP/2 frame at a time, interleaving Mint events even before request
  # EOF. Never buffer more input while the upstream send window is closed.
  defp relay(http, conn, %{monitor: monitor} = transfer) do
    window =
      if transfer.upload,
        do: HTTP.request_body_window(http, transfer.ref),
        else: 0

    eof = transfer.upload == :eof and transfer.pending == ""
    wait = if window > 0 or eof, do: 0, else: :infinity

    receive do
      {:DOWN, ^monitor, _, _, _} ->
        abort(conn)

      {:bandit, {:rst_stream, _}} ->
        Process.exit(self(), :kill)

      message when Mint.HTTP.is_connection_message(http, message) ->
        case HTTP.stream(http, message) do
          {:ok, http, events} ->
            respond(events, http, conn, transfer)

          # The server closed the idle connection and sent no answer.
          {:error, %{buffer: ""}, %Mint.TransportError{reason: reason}, []}
          when transfer.reused and transfer.status == nil and reason in @stale ->
            :stale

          _ ->
            failed(conn)
        end
    after
      wait -> upload(http, conn, transfer, window)
    end
  end

  defp upload(http, conn, %{pending: "", upload: :stream} = transfer, window) do
    opts =
      if downstream(conn),
        do: [length: 0, read_timeout: 10],
        else: [length: 65_536]

    case read_body(conn, opts) do
      {status, bytes, conn} when status in [:ok, :more] ->
        # A short read may have consumed the last DATA frame while
        # exceeding the requested length. Send EOF even at a zero window.
        ended = match?({Bandit.Adapter, %{transport: %{state: :remote_closed}}}, conn.adapter)
        next = if status == :ok or ended, do: :eof, else: :stream
        transfer = %{transfer | upload: next, pending: bytes}

        if bytes == "" and next == :stream,
          do: relay(http, conn, transfer),
          else: upload(http, conn, transfer, window)

      _ ->
        failed(conn)
    end
  end

  defp upload(http, conn, %{pending: "", upload: :eof} = transfer, _) do
    send_part(http, conn, %{transfer | upload: nil}, :eof)
  end

  defp upload(http, conn, transfer, window) do
    size = min(window, byte_size(transfer.pending))
    <<part::binary-size(size), rest::binary>> = transfer.pending
    send_part(http, conn, %{transfer | pending: rest}, part)
  end

  defp send_part(http, conn, transfer, data) do
    case HTTP.stream_request_body(http, transfer.ref, data) do
      {:ok, http} -> relay(http, conn, transfer)
      _ -> failed(conn)
    end
  end

  defp respond([], http, conn, transfer), do: relay(http, conn, transfer)

  defp respond([event | rest], http, conn, %{ref: ref, status: status} = transfer) do
    case event do
      {:status, ^ref, code} ->
        respond(rest, http, conn, %{transfer | status: code})

      {:headers, ^ref, headers} when status == 101 ->
        upgrade(conn, http, headers, rest, transfer.monitor, transfer.opts)

      {:headers, ^ref, headers} when status >= 200 and conn.state == :unset ->
        headers = headers |> end_to_end() |> Headers.sanitize_response([])

        conn =
          conn
          |> prepend_resp_headers(headers)
          |> put_resp_header("content-security-policy", Browser.iframe_csp(transfer.route))
          |> disable_compression()

        body = if HTTP.protocol(http) == :http1, do: complete(rest, ref, [])

        cond do
          conn.method == "HEAD" or status in [204, 304] ->
            result = {:respond, conn, status, ""}
            if body, do: {:done, http, result}, else: result

          # Send a response that arrived whole in one write, not in three.
          body ->
            {:done, http, {:respond, conn, status, body}}

          true ->
            respond(rest, http, send_chunked(conn, status), transfer)
        end

      {:headers, ^ref, trailers} when conn.state == :chunked ->
        trailers = Enum.filter(trailers, fn {name, _} ->
          name in ["grpc-status", "grpc-message", "grpc-status-details-bin"]
        end)

        respond(rest, http, finish_trailers(conn, trailers), transfer)

      {:data, ^ref, data} ->
        case chunk(conn, data) do
          {:ok, conn} -> respond(rest, http, conn, transfer)
          {:error, _} -> conn
        end

      {:done, ^ref} ->
        {:done, http, conn}

      {:error, ^ref, _} ->
        failed(conn)

      _ ->
        respond(rest, http, conn, transfer)
    end
  end

  defp complete([{:data, ref, data} | rest], ref, body), do: complete(rest, ref, [body | data])
  defp complete([{:done, ref}], ref, body), do: IO.iodata_to_binary(body)
  defp complete(_, _, _), do: nil

  defp failed(%{state: :unset} = conn), do: {:respond, conn, 502, "upstream failed"}
  defp failed(conn), do: abort(conn)

  defp abort(conn) do
    reset_stream(downstream(conn))
    Process.exit(self(), :kill)
  end

  # Plug 1.20 has no response trailer API. Use the same connection messages
  # as Bandit 1.12's HTTP/2 transport. A trailer block has no :status and
  # ends the stream, so Bandit must not append an empty DATA frame afterwards.
  defp downstream(%{adapter: {Bandit.Adapter, %{transport: %Bandit.HTTP2.Stream{} = stream}}}),
    do: {stream.connection_pid, stream.stream_id}

  defp downstream(_), do: nil

  defp reset_stream(nil), do: :ok
  defp reset_stream({pid, id}), do: send(pid, {{:send_rst_stream, 8}, id})

  # The body stays as the sandbox sent it.
  defp disable_compression(%{adapter: {Bandit.Adapter, adapter}} = conn),
    do: %{conn | adapter: {Bandit.Adapter, %{adapter | content_encoding: nil}}}

  defp disable_compression(conn), do: conn

  defp finish_trailers(conn, []), do: conn

  defp finish_trailers(conn, trailers) do
    if target = downstream(conn) do
      {pid, id} = target
      {mod, adapter} = conn.adapter
      stream = adapter.transport
      state = if stream.state == :remote_closed, do: :closed, else: :local_closed
      send(pid, {{:send_headers, trailers, true}, id})
      %{conn | state: :sent, adapter: {mod, %{adapter | transport: %{stream | state: state}}}}
    else
      conn
    end
  end

  defp websocket?(conn) do
    Browser.websocket_upgrade?(conn.method, conn.req_headers) and
      Bandit.WebSocket.UpgradeValidation.validate_upgrade(conn) == :ok
  end

  defp upgrade_headers, do: [{"connection", "Upgrade"}, {"upgrade", "websocket"}]

  # Once both endpoints have switched protocols the payload is opaque.
  # Keep the Bandit handler registered and relay masked frames unchanged.
  defp upgrade(conn, http, headers, events, monitor, opts) do
    with true <- websocket?(conn),
         {Bandit.Adapter, %{transport: %Bandit.HTTP1.Socket{socket: client, buffer: buffered}}} <-
           conn.adapter,
         [key] <- get_req_header(conn, "sec-websocket-key"),
         accept =
           Base.encode64(:crypto.hash(:sha, key <> "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")),
         [^accept] <- Headers.values(headers, "sec-websocket-accept"),
         [protocol] <- Headers.values(headers, "upgrade"),
         "websocket" <- String.downcase(protocol, :ascii) do
      inform!(conn, 101, upgrade_headers() ++ Headers.sanitize_response(end_to_end(headers), []))
      Mesh.Metrics.request(:ingress, :proxy, 101, opts)
      upstream = HTTP.get_socket(http)
      transport = if is_port(upstream), do: :gen_tcp, else: :ssl
      initial = for {:data, _, bytes} <- events, do: bytes

      with :ok <- Socket.send(client, initial),
           :ok <- transport.send(upstream, buffered),
           :ok <- Socket.setopts(client, active: :once) do
        tunnel(client, upstream, transport, monitor)
      end

      # Neither socket can return to an HTTP connection pool after a 101.
      Process.exit(self(), :kill)
    else
      _ -> {:respond, conn, 502, "invalid upgrade"}
    end
  end

  defp tunnel(%{socket: downstream} = client, upstream, transport, monitor) do
    receive do
      {type, ^downstream, data} when type in [:tcp, :ssl] ->
        with :ok <- transport.send(upstream, data),
             :ok <- Socket.setopts(client, active: :once),
             do: tunnel(client, upstream, transport, monitor)

      {type, ^upstream, data} when type in [:tcp, :ssl] ->
        with :ok <- Socket.send(client, data),
             :ok <-
               if(transport == :ssl,
                 do: :ssl.setopts(upstream, active: :once),
                 else: :inet.setopts(upstream, active: :once)
               ),
             do: tunnel(client, upstream, transport, monitor)

      {:DOWN, ^monitor, _, _, _} ->
        :closed

      {type, _} when type in [:tcp_closed, :ssl_closed] ->
        :closed

      {type, _, _} when type in [:tcp_error, :ssl_error] ->
        :closed
    end
  end

  # A caller names its own hop-by-hop headers in Connection. It cannot name a
  # header that the mesh set, or it could hide its identity from the upstream.
  defp upstream_headers(%{forwarded_headers: headers} = decision) do
    set = Map.get(decision, :set_headers, [])
    end_to_end(headers -- set) ++ set
  end

  defp end_to_end(headers) do
    excluded =
      Headers.values(headers, "connection")
      |> Enum.flat_map(&String.split(&1, ","))
      |> Enum.map(&String.downcase(String.trim(&1), :ascii))

    Enum.reject(headers, fn {name, _} -> name in @hop or name in excluded end)
  end
end
