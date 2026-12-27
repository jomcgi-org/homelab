defmodule Mesh.Frontend.Room do
  @moduledoc """
  Optional application frontend. Room membership lives in single-node ETS. A worker restart loses it. Replicas do not share rooms.

  Owners publish to an ETS snapshot of their room. Only membership changes
  run in the server. Fan-out checks live deny records before each delivery.
  """
  use GenServer
  alias Mesh.{Policy, Principal, RouteSync}

  def start_link(opts \\ []),
    do: GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))

  defp server(opts), do: opts[:room] || opts[:server] || __MODULE__

  defp table(opts) do
    case server(opts) do
      name when is_atom(name) -> name
      pid -> GenServer.call(pid, :table)
    end
  end

  def create_room(owner, id, opts \\ []),
    do: GenServer.call(server(opts), {:create, owner, id, opts})

  def join(viewer, id, pid \\ self(), opts \\ []),
    do: GenServer.call(server(opts), {:join, viewer, id, pid})

  def leave(%Principal{} = principal, id, pid \\ self(), opts \\ []),
    do: GenServer.call(server(opts), {:leave, principal, id, pid})

  def members(%Principal{} = principal, id, opts \\ []) do
    with %{} = room <- lookup(table(opts), {principal.tenant_id, id}),
         true <- manager?(room, principal) or member?(room, principal) do
      for {_, %{principal: viewer, actor_uid: uid}} <- room.viewers,
          allowed?(room, viewer),
          do: %{actor_id: viewer.actor_id, actor_uid: uid, zone: viewer.zone}
    else
      _ -> []
    end
  end

  defp member?(room, principal) do
    allowed?(room, principal) and
      Enum.any?(room.viewers, fn {_, viewer} -> same_viewer?(principal, viewer) end)
  end

  defp same_viewer?(principal, viewer) do
    principal.actor_id == viewer.principal.actor_id and
      Principal.actor_uid(principal) == viewer.actor_uid
  end

  defp manager?(room, principal) do
    uid = Principal.actor_uid(principal)

    principal.tenant_id == room.tenant_id and not Principal.expired?(principal) and
      not revoked?(room, uid) and (uid == room.owner_uid or admin?(room, principal))
  end

  defp admin?(room, principal) do
    with {:ok, snapshot} <- Mesh.PolicyStore.get_snapshot(room.policy[:table]),
         %{} = tenant <- snapshot.tenants[room.tenant_id] do
      principal.zone in tenant.admin_zones or
        Enum.any?(principal.groups, &(&1 in tenant.admin_groups))
    else
      _ -> false
    end
  end

  def broadcast(sender, id, payload, opts \\ []) do
    table = table(opts)

    with %{owner_uid: uid} = room <- lookup(table, {sender.tenant_id, id}),
         true <- sender.tenant_id == room.tenant_id and Principal.actor_uid(sender) == uid,
         false <- Principal.expired?(sender) or revoked?(room, uid) do
      delivered =
        Enum.count(room.viewers, fn {pid, viewer} ->
          if allowed?(room, viewer.principal) do
            send(pid, {:room_event, id, payload})
            true
          else
            false
          end
        end)

      {:ok, %{delivered: delivered}}
    else
      _ -> {:error, :not_found}
    end
  end

  defp lookup(table, id), do: :ets.lookup_element(table, id, 2, nil)

  @impl true
  def init(opts) do
    name = Keyword.get(opts, :name, __MODULE__)

    table =
      if name,
        do: :ets.new(name, [:named_table, :protected, read_concurrency: true]),
        else: :ets.new(:rooms, [:protected, read_concurrency: true])

    sync = GenServer.whereis(opts[:route_sync] || RouteSync)
    :ok = RouteSync.subscribe(self(), route_sync: sync)

    {:ok,
     %{
       table: table,
       monitors: %{},
       sync: Process.monitor(sync),
       routes: [route_table: opts[:route_table] || :mesh_route_sync],
       policy: [table: opts[:policy_table] || opts[:table] || :mesh_policy_store],
       max_rooms: opts[:max_rooms] || 1024,
       max_viewers: opts[:max_viewers_per_room] || 256
     }}
  end

  @impl true
  def handle_call(:table, _, state), do: {:reply, state.table, state}

  def handle_call({:create, owner, id, opts}, _, state) do
    room = %{
      room_id: id,
      tenant_id: owner.tenant_id,
      owner_uid: Principal.actor_uid(owner),
      zone: opts[:target_zone] || owner.zone,
      route_id: opts[:route_id],
      owner_binding: nil,
      viewers: %{},
      routes: state.routes,
      policy: state.policy
    }

    room = bind_route(room)

    cond do
      is_nil(room) or Principal.expired?(owner) or revoked?(room, room.owner_uid) ->
        {:reply, {:error, :not_found}, state}

      :ets.member(state.table, {owner.tenant_id, id}) ->
        {:reply, {:error, :conflict}, state}

      :ets.info(state.table, :size) >= state.max_rooms ->
        {:reply, {:error, :overloaded}, state}

      true ->
        store(state, room)
        {:reply, {:ok, Map.drop(room, [:routes, :policy, :viewers, :owner_binding])}, state}
    end
  end

  def handle_call({:join, principal, id, pid}, _, state) do
    key = {principal.tenant_id, id}
    room = lookup(state.table, key)
    uid = Principal.actor_uid(principal)

    cond do
      is_nil(room) or not is_pid(pid) or not allowed?(room, principal) ->
        {:reply, {:error, :not_found}, state}

      viewer = room.viewers[pid] ->
        result =
          if viewer.principal == principal, do: {:ok, viewer.ref}, else: {:error, :conflict}

        {:reply, result, state}

      map_size(room.viewers) >= state.max_viewers ->
        {:reply, {:error, :overloaded}, state}

      true ->
        ref = Process.monitor(pid)
        viewer = %{pid: pid, principal: principal, actor_uid: uid, ref: ref}
        store(state, put_in(room.viewers[pid], viewer))
        {:reply, {:ok, ref}, put_in(state.monitors[ref], {key, pid})}
    end
  end

  def handle_call({:leave, principal, id, pid}, _, state) do
    key = {principal.tenant_id, id}

    with %{} = room <- lookup(state.table, key),
         %{} = viewer <- room.viewers[pid],
         true <-
           manager?(room, principal) or
             (same_viewer?(principal, viewer) and allowed?(room, principal)) do
      {:reply, :ok, remove(state, key, pid)}
    else
      _ -> {:reply, {:error, :not_found}, state}
    end
  end

  defp store(state, room), do: :ets.insert(state.table, {{room.tenant_id, room.room_id}, room})

  defp remove(state, id, pid) do
    with %{} = room <- lookup(state.table, id),
         %{ref: ref} <- room.viewers[pid] do
      Process.demonitor(ref, [:flush])
      store(state, %{room | viewers: Map.delete(room.viewers, pid)})
      %{state | monitors: Map.delete(state.monitors, ref)}
    else
      _ -> state
    end
  end

  defp bind_route(%{route_id: nil} = room), do: room

  defp bind_route(room) do
    case RouteSync.lookup_route(room.route_id, room.routes) do
      {:ok, route}
      when route.tenant_id == room.tenant_id and route.owner_actor_uid == room.owner_uid ->
        %{room | zone: route.owner_zone || room.zone, owner_binding: RouteSync.owner_binding(route)}

      {:error, :not_found} ->
        room

      _ ->
        nil
    end
  end

  defp revoked?(room, uid),
    do: RouteSync.revoked?(room.tenant_id, room.route_id, uid, room.routes) or not bound?(room)

  # An alias can move to another actor and back before this server handles the
  # notice, so compare the generation as well as the owner. Each delivery calls
  # this, because a broadcast runs outside the server.
  defp bound?(%{route_id: nil}), do: true

  defp bound?(room) do
    case RouteSync.lookup_route(room.route_id, room.routes) do
      {:ok, route} ->
        route.tenant_id == room.tenant_id and route.owner_actor_uid == room.owner_uid and
          RouteSync.owner_binding(route) == room.owner_binding

      {:error, :not_found} ->
        is_nil(room.owner_binding) and not RouteSync.route_retired?(room.route_id, room.routes)

      _ ->
        false
    end
  end

  defp allowed?(room, viewer) do
    Policy.authorize(viewer, room, :discover, room.policy) == :allow and
      Policy.authorize(viewer, room, :route, room.policy) == :allow and
      not revoked?(room, Principal.actor_uid(viewer))
  end

  @impl true
  def handle_info({:DOWN, ref, _, _, _}, %{sync: ref} = state) do
    for {_, room} <- :ets.tab2list(state.table), do: evict(state, room, :lease_expired, :all)
    {:stop, :shutdown, state}
  end

  def handle_info({:DOWN, ref, :process, _, _}, state) do
    case state.monitors[ref] do
      {id, pid} -> {:noreply, remove(state, id, pid)}
      nil -> {:noreply, state}
    end
  end

  def handle_info({:mesh_route_update, _}, state), do: {:noreply, state}

  # A room stays with its owner, so it ends with the binding (MESH-8).
  def handle_info({:mesh_route_changed, id}, state) do
    live = match?({:ok, _}, RouteSync.lookup_route(id, state.routes))
    reason = if live, do: :rebound, else: :lease_expired

    state =
      for {_, room} <- :ets.tab2list(state.table),
          room.route_id == id and not bound?(room),
          reduce: state,
          do: (state -> evict(state, room, reason, :all))

    {:noreply, state}
  end

  def handle_info({:mesh_tombstone, deny}, state) do
    state =
      for {_, room} <- :ets.tab2list(state.table),
          room.tenant_id == deny.tenant_id,
          reduce: state do
        state ->
          case deny.kind do
            :tenant ->
              evict(state, room, :tenant, :all)

            :route when room.route_id == deny.route_id ->
              evict(state, room, deny[:reason] || :route, :all)

            :principal when deny.actor_uid == room.owner_uid ->
              evict(state, room, :principal, :all)

            :principal ->
              evict(state, room, :principal, deny.actor_uid)

            _ ->
              state
          end
      end

    {:noreply, state}
  end

  defp evict(state, room, reason, uid) do
    {removed, kept} =
      Map.split_with(room.viewers, fn {_, viewer} -> uid == :all or viewer.actor_uid == uid end)

    if uid == :all,
      do: :ets.delete(state.table, {room.tenant_id, room.room_id}),
      else: store(state, %{room | viewers: kept})

    for {pid, %{ref: ref}} <- removed, reduce: state do
      state ->
        Process.demonitor(ref, [:flush])
        send(pid, {:room_revoked, room.room_id, reason})
        %{state | monitors: Map.delete(state.monitors, ref)}
    end
  end
end
