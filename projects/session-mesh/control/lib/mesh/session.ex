defmodule Mesh.Session do
  @moduledoc """
  One live actor owns its inbox, outstanding asks and consumed reply IDs.
  Admission and consumption happen in the same state-machine event. No
  session waits on another session while handling an event.
  """
  @behaviour :gen_statem
  alias Mesh.{Policy, Principal, ReplyToken, Runtime, SessionSup, Topic}

  def child_spec(arg),
    do: %{id: __MODULE__, start: {__MODULE__, :start_link, [arg]}, restart: :temporary}

  def start_link(opts, {principal, stream}) do
    :gen_statem.start_link(__MODULE__, {opts, principal, stream}, [])
  end

  def info(pid), do: call(pid, :info)
  def reattach(pid, principal, stream \\ nil), do: call(pid, {:attach, principal, stream})
  def park(pid), do: call(pid, :park)
  def detach(pid), do: call(pid, :detach)
  def drain(pid), do: call(pid, :draining)
  def supersede(pid), do: call(pid, :superseded)
  def mesh_inbox(pid, limit \\ :all), do: call(pid, {:inbox, limit})
  def ack(pid, ids), do: call(pid, {:ack, List.wrap(ids)})
  def set_topics(pid, topics), do: call(pid, {:topics, topics})
  def expose(pid, route), do: call(pid, {:expose, route})
  def unexpose(pid, id), do: call(pid, {:unexpose, id})
  def route(pid, id, principal), do: call(pid, {:route, id, principal})

  def notify(sender, target, payload, opts) do
    with {:ok, pid} <- SessionSup.lookup({:actor, sender.tenant_id, target}, opts) do
      call(pid, {:deliver, sender, :notify, payload, opts[:topic], nil, nil})
    end
  end

  def ask(owner, sender, target, payload, opts) do
    with {:ok, pid} <- SessionSup.lookup({:actor, sender.tenant_id, target}, opts),
         {:ok, %{principal: recipient}} <- info(pid),
         :ok <- authorize(sender, recipient, :ask, opts),
         :ok <- check_payload(payload, opts[:config].limits) do
      ask_id = id()
      expiry = System.system_time(:second) + (opts[:timeout_s] || 60)

      claims = %{
        tenant_id: sender.tenant_id,
        origin_id: sender.actor_id,
        origin_actor_uid: Principal.actor_uid(sender),
        ask_id: ask_id,
        replier_actor_id: recipient.actor_id,
        replier_actor_uid: Principal.actor_uid(recipient),
        expiry: expiry
      }

      with {:ok, token} <- ReplyToken.mint(claims, opts),
           :ok <- call(owner, {:register, sender, ask_id, expiry}) do
        case call(pid, {:deliver, sender, :ask, payload, opts[:topic], token, recipient}) do
          {:ok, _} ->
            {:ok, %{ask_id: ask_id}}

          error ->
            call(owner, {:cancel, ask_id})
            error
        end
      end
    end
  end

  def reply(sender, token, payload, opts) do
    with {:ok, claims} <- ReplyToken.verify(token, sender, opts),
         {:ok, pid} <-
           SessionSup.lookup({:actor_uid, sender.tenant_id, claims.origin_actor_uid}, opts) do
      call(pid, {:reply, sender, claims, payload})
    else
      _ -> {:error, :not_found}
    end
  end

  defp call(pid, request) do
    :gen_statem.call(pid, request, 5_000)
  catch
    :exit, {:timeout, _} -> {:error, :overloaded}
    :exit, _ -> {:error, :not_found}
  end

  @impl true
  def callback_mode, do: :handle_event_function

  @impl true
  def init({opts, principal, stream}) do
    # DynamicSupervisor serializes starts. Check ownership again here to close
    # the race between two concurrent lookups before either actor has joined.
    actor = {:actor, principal.tenant_id, principal.actor_id}
    uid = {:actor_uid, principal.tenant_id, Principal.actor_uid(principal)}

    case {SessionSup.lookup(actor, opts), SessionSup.lookup(uid, opts)} do
      {{:ok, pid}, _} ->
        {:stop, {:already_started, pid}}

      {_, {:ok, _}} ->
        {:stop, :not_found}

      _ ->
        data = %{
          opts: opts,
          principal: principal,
          topics: principal.attested_topics,
          generation: 1,
          wake: :attached,
          monitor: monitor(stream),
          inbox: :queue.new(),
          bytes: 0,
          pending: %{},
          consumed: %{},
          routes: %{}
        }

        join(data, [actor, uid, {:tenant, principal.tenant_id} | topic_groups(data)])
        {:ok, :attached, data, [expiry_timer(data)]}
    end
  end

  @impl true
  def handle_event({:call, from}, :info, state, data) do
    result = Map.take(data, [:principal, :topics, :generation, :bytes]) |> Map.put(:state, state)
    respond(from, {:ok, result})
  end

  def handle_event({:call, from}, :detach, _, data) do
    leave(data)
    {:stop_and_reply, :normal, [{:reply, from, :ok}]}
  end

  def handle_event({:call, from}, next, state, data)
      when state in [:attached, :parked] and next in [:draining, :superseded] do
    leave(data)

    {:next_state, next, data,
     [{:reply, from, :ok}, {:state_timeout, data.opts[:grace_ms] || 1_000, :stop}]}
  end

  def handle_event(:state_timeout, :stop, _, _), do: {:stop, :normal}

  def handle_event({:call, from}, {:attach, principal, stream}, state, data)
      when state in [:attached, :parked] do
    if same_owner?(data.principal, principal) and not Principal.expired?(principal) do
      demonitor(data.monitor)

      next = %{
        data
        | principal: principal,
          wake: :attached,
          generation: data.generation + 1,
          monitor: monitor(stream)
      }

      claimed =
        Enum.filter(
          data.topics,
          &(&1.source == :claimed and Policy.can_join_topic?(principal, &1, data.opts))
        )

      next = update_topics(next, claimed)
      {:next_state, :attached, next, [{:reply, from, {:ok, self()}}, expiry_timer(next)]}
    else
      respond(from, {:error, :not_found})
    end
  end

  def handle_event({:call, from}, :park, :attached, data), do: parked(data, [{:reply, from, :ok}])

  def handle_event(:info, {:DOWN, ref, :process, _, _}, :attached, %{monitor: ref} = data),
    do: parked(data, [])

  def handle_event(:info, {:wake, generation, result}, :parked, %{generation: generation} = data) do
    # A successful wake covers all queued messages for this attachment.
    wake = if match?({:ok, _}, result), do: :sent, else: :idle
    {:keep_state, %{data | wake: wake}}
  end

  def handle_event(:state_timeout, {:idle, generation}, :parked, %{generation: generation}),
    do: {:stop, :normal}

  def handle_event({:timeout, :expiry}, generation, _, %{generation: generation}),
    do: {:stop, :normal}

  def handle_event({:call, from}, request, state, data) when state in [:attached, :parked] do
    dispatch(request, from, data)
  end

  def handle_event({:call, from}, _, _, _), do: respond(from, {:error, :not_found})
  def handle_event(_, _, _, _), do: :keep_state_and_data

  defp parked(data, actions) do
    demonitor(data.monitor)
    idle = {:state_timeout, data.opts[:idle_ttl_ms] || 60_000, {:idle, data.generation}}
    {:next_state, :parked, %{data | monitor: nil, wake: :idle}, [idle | actions]}
  end

  defp expiry_timer(data) do
    remaining = DateTime.diff(data.principal.expires_at, DateTime.utc_now(), :millisecond)
    {{:timeout, :expiry}, max(0, remaining), data.generation}
  end

  defp monitor(nil), do: nil
  defp monitor(stream), do: Process.monitor(stream)
  defp demonitor(nil), do: :ok
  defp demonitor(ref), do: Process.demonitor(ref, [:flush])

  defp dispatch({:inbox, limit}, from, data) do
    messages = for {message, _} <- :queue.to_list(data.inbox), do: message
    respond(from, {:ok, if(limit == :all, do: messages, else: Enum.take(messages, limit))})
  end

  defp dispatch({:ack, ids}, from, data) do
    ids = MapSet.new(ids)

    {removed, kept} =
      Enum.split_with(:queue.to_list(data.inbox), fn {msg, _} ->
        MapSet.member?(ids, msg.msg_id)
      end)

    bytes = Enum.reduce(removed, data.bytes, fn {_, size}, bytes -> bytes - size end)
    respond(from, {:ok, length(removed)}, %{data | inbox: :queue.from_list(kept), bytes: bytes})
  end

  defp dispatch({:topics, topics}, from, data) do
    if Enum.all?(
         topics,
         &(&1.source == :claimed and Policy.can_join_topic?(data.principal, &1, data.opts))
       ) do
      next = update_topics(data, topics)
      respond(from, {:ok, Enum.map(next.topics, &Topic.to_map/1)}, next)
    else
      respond(from, {:error, :forbidden})
    end
  end

  defp dispatch({:expose, route}, from, data) do
    id = id()
    join(data, [{:route, data.principal.tenant_id, id}])
    route = Map.put(route, :route_id, id)
    respond(from, {:ok, route}, put_in(data.routes[id], route))
  end

  defp dispatch({:unexpose, id}, from, data) do
    if Map.has_key?(data.routes, id) do
      :pg.leave(scope(data), {:route, data.principal.tenant_id, id}, self())
      respond(from, :ok, %{data | routes: Map.delete(data.routes, id)})
    else
      respond(from, {:error, :not_found})
    end
  end

  defp dispatch({:route, id, caller}, from, data) do
    with {:ok, route} <- Map.fetch(data.routes, id),
         :ok <- authorize(caller, data.principal, :route, data.opts),
         true <- audience?(caller, route) do
      respond(from, {:ok, route})
    else
      _ -> respond(from, {:error, :not_found})
    end
  end

  defp dispatch({:deliver, sender, action, payload, topic, token, expected}, from, data) do
    with true <- is_nil(expected) or expected == data.principal,
         :ok <- authorize(sender, data.principal, action, data.opts),
         {:ok, next, msg_id} <- enqueue(data, sender, payload, topic, token) do
      respond(from, {:ok, %{msg_id: msg_id}}, next)
    else
      false -> respond(from, {:error, :not_found})
      error -> respond(from, error)
    end
  end

  defp dispatch({:register, sender, id, expiry}, from, data) do
    data = prune(data)

    cond do
      data.principal != sender ->
        respond(from, {:error, :not_found})

      map_size(data.pending) >= data.opts[:config].limits.mailbox_max_msgs ->
        respond(from, {:error, :overloaded})

      true ->
        respond(from, :ok, put_in(data.pending[id], expiry))
    end
  end

  defp dispatch({:cancel, id}, from, data),
    do: respond(from, :ok, %{data | pending: Map.delete(data.pending, id)})

  defp dispatch({:reply, sender, claims, payload}, from, data) do
    with true <- claims.origin_id == data.principal.actor_id,
         true <- claims.expiry > System.system_time(:second),
         :ok <- check_payload(payload, data.opts[:config].limits) do
      hash = :crypto.hash(:sha256, :erlang.term_to_binary(payload, [:deterministic]))
      consume(prune(data), from, claims.ask_id, hash, sender, payload)
    else
      false -> respond(from, {:error, :not_found})
      error -> respond(from, error)
    end
  end

  defp dispatch(_, from, _), do: respond(from, {:error, :not_found})

  defp consume(data, from, id, hash, sender, payload) do
    case {Map.has_key?(data.pending, id), Map.get(data.consumed, id)} do
      {true, nil} ->
        case enqueue(data, sender, payload, nil, nil, id) do
          {:ok, next, _} ->
            consumed = Map.put(next.consumed, id, {hash, System.monotonic_time(:millisecond)})

            respond(from, {:ok, :accepted}, %{
              next
              | pending: Map.delete(next.pending, id),
                consumed: consumed
            })

          error ->
            respond(from, error)
        end

      {false, {^hash, _}} ->
        respond(from, {:ok, :replayed}, data)

      _ ->
        respond(from, {:error, :not_found}, data)
    end
  end

  defp prune(data) do
    now = System.system_time(:second)
    cutoff = System.monotonic_time(:millisecond) - (data.opts[:retry_window_ms] || 60_000)

    %{
      data
      | pending: Map.reject(data.pending, fn {_, expiry} -> expiry <= now end),
        consumed: Map.reject(data.consumed, fn {_, {_, at}} -> at <= cutoff end)
    }
  end

  defp enqueue(data, sender, payload, topic, token, msg_id \\ id()) do
    limits = data.opts[:config].limits
    payload_bytes = payload_size(payload)
    size = payload_bytes + if(topic, do: payload_size(topic), else: 0)

    if payload_bytes > limits.max_payload_bytes or
         :queue.len(data.inbox) >= limits.mailbox_max_msgs or
         data.bytes + size > limits.mailbox_max_bytes do
      {:error, :overloaded}
    else
      {_, identity} = Policy.sender_identity(sender, data.principal, data.opts)

      message = %{
        tenant_id: sender.tenant_id,
        msg_id: msg_id,
        from: identity,
        from_zone: sender.zone,
        topic: topic,
        reply_to: token,
        payload: payload,
        received_at: System.system_time(:millisecond)
      }

      next = %{data | inbox: :queue.in({message, size}, data.inbox), bytes: data.bytes + size}
      {:ok, maybe_wake(next), msg_id}
    end
  end

  defp maybe_wake(%{wake: :idle, principal: %{runtime_binding: binding} = principal} = data)
       when not is_nil(binding) do
    {adapter, opts} = Runtime.adapter(data.opts)
    opts = Keyword.put(opts, :timeout, data.opts[:config].limits.wake_timeout_ms)
    owner = self()
    generation = data.generation

    case Task.Supervisor.start_child(data.opts[:wake_tasks] || Mesh.WakeTasks, fn ->
           result =
             adapter.wake(principal.tenant_id, binding.actor_uid, binding.activation_id, opts)

           send(owner, {:wake, generation, result})
         end) do
      {:ok, _} -> %{data | wake: :pending}
      {:error, :max_children} -> data
    end
  catch
    :exit, _ -> data
  end

  defp maybe_wake(data), do: data

  defp check_payload(payload, limits) do
    if payload_size(payload) > limits.max_payload_bytes, do: {:error, :overloaded}, else: :ok
  end

  defp payload_size(payload) when is_binary(payload), do: byte_size(payload)
  defp payload_size(payload), do: Jason.encode_to_iodata!(payload) |> IO.iodata_length()

  defp authorize(sender, recipient, action, opts) do
    if Policy.authorize(sender, recipient, :discover, opts) == :allow and
         Policy.authorize(sender, recipient, action, opts) == :allow,
       do: :ok,
       else: {:error, :not_found}
  end

  defp audience?(caller, route) do
    principals = route[:allow_principals]
    groups = route[:allow_groups]

    (is_nil(principals) and is_nil(groups)) or caller.actor_id in (principals || []) or
      Enum.any?(caller.groups, &(&1 in (groups || [])))
  end

  defp same_owner?(a, b),
    do:
      a.tenant_id == b.tenant_id and a.actor_id == b.actor_id and
        Principal.actor_uid(a) == Principal.actor_uid(b)

  defp update_topics(data, claimed) do
    topics = Enum.uniq_by(data.principal.attested_topics ++ claimed, &{&1.kind, &1.key})
    next = %{data | topics: topics}
    old_groups = topic_groups(data)
    new_groups = topic_groups(next)
    join(data, new_groups -- old_groups)
    for group <- old_groups -- new_groups, do: :pg.leave(scope(data), group, self())
    next
  end

  defp topic_groups(data),
    do: for(t <- data.topics, do: {:topic, data.principal.tenant_id, t.kind, t.key})

  defp scope(data), do: data.opts[:pg] || :mesh_pg
  defp join(data, groups), do: Enum.each(Enum.uniq(groups), &:pg.join(scope(data), &1, self()))

  defp leave(data) do
    p = data.principal
    for id <- Map.keys(data.routes), do: :pg.leave(scope(data), {:route, p.tenant_id, id}, self())

    for group <- [
          {:actor, p.tenant_id, p.actor_id},
          {:actor_uid, p.tenant_id, Principal.actor_uid(p)},
          {:tenant, p.tenant_id} | topic_groups(data)
        ],
        do: :pg.leave(scope(data), group, self())
  end

  defp id, do: Base.url_encode64(:crypto.strong_rand_bytes(16), padding: false)
  defp respond(from, result), do: {:keep_state_and_data, [{:reply, from, result}]}
  defp respond(from, result, data), do: {:keep_state, data, [{:reply, from, result}]}
end
