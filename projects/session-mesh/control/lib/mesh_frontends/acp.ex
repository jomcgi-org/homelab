defmodule Mesh.Frontend.ACP do
  @moduledoc """
  Optional application frontend. Thread state lives in single-node ETS. A worker restart loses it. Replicas do not share threads.

  User threads retain their turns across suspension. The durable actor key
  owns the current binding and the FIFO of prompts waiting for a restore.
  A local actor transport can receive prompts via the optional actor_pid.
  """
  use GenServer
  alias Mesh.{Policy, Principal, Provisioner, RouteSync}

  def start_link(opts \\ []),
    do: GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))

  defp call(opts, message),
    do: GenServer.call(opts[:acp] || opts[:server] || __MODULE__, message, :infinity)

  def open_thread(caller, uid, opts \\ []), do: call(opts, {:open, caller, uid, opts})

  def send_prompt(caller, id, prompt, opts \\ []),
    do: call(opts, {:user, caller, id, {:prompt, prompt}})

  def get_thread(caller, id, opts \\ []), do: call(opts, {:user, caller, id, :get})
  def suspend_thread_actor(id, opts \\ []), do: call(opts, {:actor, id, :suspend})
  def resume_thread_actor(id, opts \\ []), do: call(opts, {:actor, id, :resume})

  def deliver_reply(id, turn, payload, opts \\ []),
    do: call(opts, {:actor, id, {:reply, turn, payload}})

  @impl true
  def init(opts) do
    Process.flag(:trap_exit, true)
    sync = GenServer.whereis(opts[:route_sync] || RouteSync)
    :ok = RouteSync.subscribe(self(), route_sync: sync)

    {:ok,
     %{
       threads: :ets.new(:threads, [:private]),
       actors: %{},
       jobs: %{},
       sync: Process.monitor(sync),
       routes: [route_table: opts[:route_table] || :mesh_route_sync],
       provisioner: opts[:provisioner] || Provisioner,
       resolver: opts[:actor_resolver],
       runtime: opts[:runtime],
       policy: [table: opts[:policy_table] || opts[:table] || :mesh_policy_store]
     }}
  end

  @impl true
  def handle_call({:open, caller, uid, opts}, from, state) do
    tenant = opts[:target_tenant_id] || opts[:tenant_id] || caller.tenant_id

    thread = %{
      thread_id: id(),
      tenant_id: tenant,
      actor_uid: uid,
      caller: caller,
      zone: nil,
      route_id: opts[:route_id],
      owner_binding: nil,
      subscriber_pid: opts[:subscriber_pid],
      actor_pid: opts[:actor_pid],
      turns: [],
      replies: []
    }

    with true <- tenant == caller.tenant_id and not Principal.expired?(caller),
         {:ok, thread} <- bind_route(state, thread),
         true <- allowed?(state, caller, thread) do
      store(state, thread)
      activate(state, thread, from, :open)
    else
      _ -> {:reply, {:error, :not_found}, state}
    end
  end

  def handle_call({:user, caller, id, op}, from, state) do
    with %{} = thread <- lookup(state, id),
         true <- caller.actor_id == thread.caller.actor_id,
         true <- Principal.actor_uid(caller) == Principal.actor_uid(thread.caller),
         true <- allowed?(state, caller, thread) do
      case op do
        :get ->
          binding = state.actors[key(thread)]

          view =
            thread
            |> Map.drop([:caller, :owner_binding, :subscriber_pid, :actor_pid])
            |> Map.merge(%{
              activation_id: binding && binding.activation_id,
              suspended: is_nil(binding),
              turns: Enum.reverse(thread.turns),
              replies: Enum.reverse(thread.replies)
            })

          {:reply, {:ok, view}, state}

        {:prompt, _} ->
          activate(state, %{thread | caller: caller}, from, op)
      end
    else
      _ -> {:reply, {:error, :not_found}, state}
    end
  end

  def handle_call({:actor, id, op}, from, state) do
    with %{} = thread <- lookup(state, id),
         true <- allowed?(state, thread.caller, thread) do
      case op do
        :suspend ->
          suspend(state, thread, from)

        :resume ->
          activate(state, thread, from, :resume)

        {:reply, turn, payload} ->
          if Enum.any?(thread.turns, &(&1.turn_id == turn)) do
            reply = %{turn_id: turn, payload: payload}
            store(state, %{thread | replies: [reply | thread.replies]})
            notify(thread, {:acp_reply, id, turn, payload})
            {:reply, :ok, state}
          else
            {:reply, {:error, :not_found}, state}
          end
      end
    else
      _ -> {:reply, {:error, :not_found}, state}
    end
  end

  # Only the configured resolver or runtime may supply a missing target zone.
  defp bind_route(state, thread) do
    route = if thread.route_id, do: RouteSync.lookup_route(thread.route_id, state.routes)

    case route do
      {:ok, %{owner_zone: zone} = route}
      when route.tenant_id == thread.tenant_id and route.owner_actor_uid == thread.actor_uid and
             is_binary(zone) and zone != "" ->
        {:ok, %{thread | zone: zone, owner_binding: RouteSync.owner_binding(route)}}

      missing when missing in [nil, {:error, :not_found}] ->
        resolve_actor(state, thread)

      _ ->
        {:error, :not_found}
    end
  end

  defp resolve_actor(state, %{tenant_id: tenant, actor_uid: uid, route_id: id} = thread) do
    result =
      cond do
        is_function(state.resolver, 2) -> state.resolver.(tenant, uid)
        state.runtime && id ->
          {adapter, opts} = state.runtime
          adapter.lookup_route(tenant, id, opts)

        true -> :error
      end

    case result do
      {:ok, %{tenant_id: ^tenant, actor_uid: ^uid, zone: zone}}
      when is_binary(zone) and zone != "" ->
        {:ok, %{thread | zone: zone}}

      _ ->
        {:error, :not_found}
    end
  rescue
    _ -> {:error, :not_found}
  catch
    :exit, _ -> {:error, :not_found}
  end

  # An alias can move to another actor and back before this server handles the
  # notice, so compare the generation as well as the owner.
  defp bound?(_, %{route_id: nil}), do: true

  defp bound?(state, thread) do
    case RouteSync.lookup_route(thread.route_id, state.routes) do
      {:ok, route} ->
        route.tenant_id == thread.tenant_id and route.owner_actor_uid == thread.actor_uid and
          RouteSync.owner_binding(route) == thread.owner_binding

      {:error, :not_found} ->
        is_nil(thread.owner_binding) and not RouteSync.route_retired?(thread.route_id, state.routes)

      _ ->
        false
    end
  end

  defp allowed?(state, caller, thread) do
    bound?(state, thread) and
      Policy.authorize(caller, thread, :ask, state.policy) == :allow and
      Policy.authorize(caller, thread, :route, state.policy) == :allow and
      not RouteSync.revoked?(
        thread.tenant_id,
        thread.route_id,
        Principal.actor_uid(caller),
        state.routes
      ) and
      not RouteSync.revoked?(thread.tenant_id, thread.route_id, thread.actor_uid, state.routes)
  end

  defp id, do: Base.url_encode64(:crypto.strong_rand_bytes(16), padding: false)
  defp key(thread), do: {thread.tenant_id, thread.actor_uid}
  defp store(state, thread), do: :ets.insert(state.threads, {thread.thread_id, thread})
  defp lookup(state, id), do: :ets.lookup_element(state.threads, id, 2, nil)

  defp notify(thread, message) do
    if is_pid(thread.subscriber_pid), do: send(thread.subscriber_pid, message)
  end

  defp suspend(state, thread, from) do
    key = key(thread)
    binding = state.actors[key]

    cond do
      state.jobs[key] ->
        {:reply, {:error, :overloaded}, state}

      is_nil(binding) ->
        {:reply, {:ok, %{}}, state}

      true ->
        server = state.provisioner

        task =
          Task.async(fn ->
            Provisioner.suspend(thread.tenant_id, thread.actor_uid, binding.activation_id,
              server: server
            )
          end)

        job = %{ref: task.ref, op: :suspend, from: from}
        {:noreply, put_in(state.jobs[key], job)}
    end
  end

  defp activate(state, thread, from, op) do
    key = key(thread)
    request = {from, thread.thread_id, thread.caller, op}

    case state.jobs[key] do
      %{op: :suspend} ->
        if op == :open, do: :ets.delete(state.threads, thread.thread_id)
        {:reply, {:error, :overloaded}, state}

      %{op: :ensure} ->
        {:noreply, update_in(state.jobs[key].pending, &:queue.in(request, &1))}

      nil ->
        if binding = state.actors[key] do
          {:reply, deliver(state, thread, op, binding, false, 0), state}
        else
          server = state.provisioner

          task =
            Task.async(fn ->
              Provisioner.ensure_actor(thread.tenant_id, thread.actor_uid, thread.zone,
                server: server
              )
            end)

          job = %{ref: task.ref, op: :ensure, pending: :queue.in(request, :queue.new())}
          {:noreply, put_in(state.jobs[key], job)}
        end
    end
  end

  defp deliver(_, thread, :open, _, _, _), do: {:ok, thread.thread_id}

  defp deliver(_, _, :resume, binding, _, flushed),
    do: {:ok, %{activation_id: binding.activation_id, flushed: flushed}}

  defp deliver(state, thread, {:prompt, prompt}, binding, queued, _) do
    turn = %{turn_id: id(), activation_id: binding.activation_id, prompt: prompt}
    store(state, %{thread | turns: [turn | thread.turns]})
    if is_pid(thread.actor_pid), do: send(thread.actor_pid, {:acp_prompt, thread.thread_id, turn})
    {:ok, %{turn_id: turn.turn_id, activation_id: turn.activation_id, queued: queued}}
  end

  @impl true
  def handle_info({:DOWN, ref, _, _, _}, %{sync: ref} = state) do
    for {_, thread} <- :ets.tab2list(state.threads), do: revoke(state, thread, :lease_expired)
    {:stop, :shutdown, state}
  end

  def handle_info({:mesh_tombstone, deny}, state) do
    for {_, thread} <- :ets.tab2list(state.threads), deny.tenant_id == thread.tenant_id do
      matches =
        case deny.kind do
          :tenant -> true
          :route -> deny.route_id == thread.route_id
          :principal -> deny.actor_uid in [Principal.actor_uid(thread.caller), thread.actor_uid]
        end

      if matches, do: revoke(state, thread, deny[:reason] || deny.kind)
    end

    {:noreply, state}
  end

  def handle_info({:mesh_route_update, _}, state), do: {:noreply, state}

  # A thread stays with the actor that it opened, so it ends with the binding
  # (MESH-8).
  def handle_info({:mesh_route_changed, id}, state) do
    live = match?({:ok, _}, RouteSync.lookup_route(id, state.routes))
    reason = if live, do: :rebound, else: :lease_expired

    for {_, thread} <- :ets.tab2list(state.threads),
        thread.route_id == id and not bound?(state, thread),
        do: revoke(state, thread, reason)

    {:noreply, state}
  end

  def handle_info({:EXIT, _, _}, state), do: {:noreply, state}

  def handle_info({:DOWN, ref, :process, _, _}, state),
    do: finish(state, ref, {:error, :unavailable})

  def handle_info({ref, result}, state) when is_reference(ref) do
    Process.demonitor(ref, [:flush])
    finish(state, ref, result)
  end

  defp revoke(state, thread, reason) do
    :ets.delete(state.threads, thread.thread_id)
    notify(thread, {:acp_revoked, thread.thread_id, reason})
  end

  defp finish(state, ref, result) do
    {key, job} = Enum.find(state.jobs, fn {_, job} -> job.ref == ref end)
    state = %{state | jobs: Map.delete(state.jobs, key)}

    case job.op do
      :suspend ->
        GenServer.reply(job.from, result)
        {:noreply, %{state | actors: Map.delete(state.actors, key)}}

      :ensure ->
        result = verified_binding(key, result)
        {resumes, pending} =
          Enum.split_with(:queue.to_list(job.pending), &match?({_, _, _, :resume}, &1))

        flushed = Enum.count(pending, &complete(state, &1, result, 0))
        Enum.each(resumes, &complete(state, &1, result, flushed))

        case result do
          {:ok, binding} -> {:noreply, put_in(state.actors[key], binding)}
          _ -> {:noreply, state}
        end
    end
  end

  defp verified_binding({tenant, uid}, {:ok, %{actor_uid: uid, activation_id: id} = binding})
       when is_binary(id) and id != "" do
    if Map.get(binding, :tenant_id, tenant) == tenant,
      do: {:ok, binding},
      else: {:error, :not_found}
  end

  defp verified_binding(_, {:error, _} = error), do: error
  defp verified_binding(_, _), do: {:error, :not_found}

  defp complete(state, {from, id, caller, op}, result, flushed) do
    reply =
      with {:ok, binding} <- result,
           %{} = thread <- lookup(state, id),
           true <- allowed?(state, caller, thread) do
        deliver(state, %{thread | caller: caller}, op, binding, true, flushed)
      else
        {:error, _} = error -> error
        _ -> {:error, :not_found}
      end

    if op == :open and match?({:error, _}, reply), do: :ets.delete(state.threads, id)
    GenServer.reply(from, reply)
    match?({:ok, %{turn_id: _}}, reply)
  end
end
