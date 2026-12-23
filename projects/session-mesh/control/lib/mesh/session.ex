defmodule Mesh.Session do
  @moduledoc """
  One live actor owns its inbox, outstanding asks and consumed reply IDs.
  Admission and consumption happen in the same state-machine event. No
  session waits on another session while handling an event.
  """
  @behaviour :gen_statem
  alias Mesh.{Policy, Principal, ReplyToken, Runtime, SessionSup, Topic}
  alias Mesh.Store.Mailbox

  def child_spec(arg),
    do: %{id: __MODULE__, start: {__MODULE__, :start_link, [arg]}, restart: :temporary}

  @max_hops 3
  @active [:attached, :parked]

  def start_link(opts, args) do
    :gen_statem.start_link(__MODULE__, {opts, args}, [])
  end

  def info(pid), do: call(pid, :info)

  def reattach(pid, principal, stream \\ nil, epoch \\ 0),
    do: call(pid, {:attach, principal, stream, epoch})

  @spec handoff_to_node(pid(), node(), keyword()) :: {:ok, pid()} | {:error, term()}
  def handoff_to_node(pid, target, opts) when node(pid) != target do
    call(pid, {:handoff, target, opts}, @max_hops, (opts[:timeout_ms] || 5_000) + 1_000)
  end

  def handoff_to_node(_, _, _), do: {:error, :invalid_target}

  @doc false
  def adopt(pid, snapshot), do: call(pid, {:adopt, snapshot})

  def park(pid), do: call(pid, :park)
  def detach(pid), do: call(pid, :detach)
  def drain(pid), do: call(pid, :draining)
  def supersede(pid), do: call(pid, :superseded)
  def mesh_inbox(pid, limit \\ :all), do: call(pid, {:inbox, limit})
  def ack(pid, ids), do: call(pid, {:ack, List.wrap(ids)})
  def set_topics(pid, topics), do: call(pid, {:topics, topics})
  def expose(pid, route), do: call(pid, {:expose, route})
  def unexpose(pid, id), do: call(pid, {:unexpose, id})
  def route(pid, id, principal, opts \\ []), do: unary(pid, {:route, id, principal}, opts)

  defp unary(pid, request, opts), do: call(pid, {:unary, Policy.version(opts), request})

  def notify(sender, target, payload, opts) do
    with {:ok, pid} <- SessionSup.lookup({:actor, sender.tenant_id, target}, opts) do
      unary(pid, {:deliver, sender, :notify, payload, opts[:topic], nil, nil}, opts)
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
           :ok <- unary(owner, {:register, sender, ask_id, expiry}, opts) do
        case unary(pid, {:deliver, sender, :ask, payload, opts[:topic], token, recipient}, opts) do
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
      unary(pid, {:reply, sender, claims, payload}, opts)
    else
      _ -> {:error, :not_found}
    end
  end

  # Follow redirects in the caller. Sessions never block on one another, and
  # gen_statem monitors each destination for us, including remote pids.
  defp call(pid, request, hops \\ @max_hops, timeout \\ 5_000) do
    case :gen_statem.call(pid, request, timeout) do
      {:forward, next} when hops > 0 -> call(next, request, hops - 1, timeout)
      {:forward, _} -> {:error, :not_found}
      result -> result
    end
  catch
    :exit, {:timeout, _} -> {:error, :overloaded}
    :exit, _ -> {:error, :not_found}
  end

  @impl true
  def callback_mode, do: :handle_event_function

  @impl true
  def init({opts, {principal, stream, epoch, snapshot}}) do
    scope = opts[:pg] || :mesh_pg
    actor = {:actor, principal.tenant_id, principal.actor_id}
    uid = {:actor_uid, principal.tenant_id, Principal.actor_uid(principal)}
    {ref, peers} = :pg.monitor(scope, actor)

    # DynamicSupervisor serializes starts. Close the race between two
    # concurrent local lookups, while allowing a remote duplicate to elect.
    cond do
      pid = Enum.find(peers, &(node(&1) == node())) ->
        {:stop, {:already_started, pid}}

      :pg.get_local_members(scope, uid) != [] or Principal.expired?(principal) ->
        {:stop, :not_found}

      Mesh.Cluster.draining?(opts[:cluster] || Mesh.Cluster) ->
        {:stop, :unavailable}

      true ->
        state = if snapshot, do: snapshot.state, else: :attached

        data = %{
          opts: opts,
          mailbox: mailbox(opts),
          principal: principal,
          topics: principal.attested_topics,
          generation: 1,
          session_epoch: epoch,
          pg_ref: ref,
          forward_to: nil,
          forward_ref: nil,
          monitor: monitor(stream),
          wake: if(state == :parked, do: :idle, else: :attached),
          wake_failures: 0,
          wake_ref: nil,
          inbox: :queue.new(),
          backlog: [],
          bytes: 0,
          pending: %{},
          consumed: %{},
          routes: %{}
        }

        join(data, topic_groups(data))

        with {:ok, data} <- restore(data, snapshot),
             :ok <- persist(data) do
          join(data, [actor, uid, {:tenant, principal.tenant_id}])
          announce(state, data, peers)
          timers = if state == :parked, do: [idle_timer(data)], else: []
          {:ok, state, data, [expiry_timer(data) | timers]}
        else
          {:error, _} -> {:stop, :unavailable}
        end
    end
  end

  defp mailbox(opts) do
    if opts[:config].adapters.mailbox_store.backend in [:disk, :postgres],
      do: opts[:mailbox_store] || Mailbox
  end

  # A live handoff is authoritative. A previous local copy can contain
  # messages already acknowledged on the node sending the handoff.
  defp restore(data, snapshot) when not is_nil(snapshot), do: {:ok, merge_snapshot(data, snapshot)}
  defp restore(%{mailbox: nil} = data, nil), do: {:ok, data}

  defp restore(%{principal: p} = data, nil) do
    case Mailbox.load(p.tenant_id, Principal.actor_uid(p), server: data.mailbox) do
      :not_found ->
        {:ok, data}

      {:ok, saved} ->
        next = merge_snapshot(data, Map.put(saved, :topics, []))
        {:ok, %{next | session_epoch: max(saved.session_epoch, data.session_epoch)}}

      error ->
        error
    end
  end

  defp persist(%{mailbox: nil}), do: :ok

  defp persist(%{principal: p} = data) do
    saved =
      data
      |> Map.take([:session_epoch, :pending, :consumed, :routes])
      |> Map.put(:inbox, :queue.from_list(entries(data)))

    Mailbox.save(p.tenant_id, Principal.actor_uid(p), saved, server: data.mailbox)
  end

  # Stop on an ambiguous write. The next attachment reads the committed
  # snapshot before accepting further deliveries or acknowledging a retry.
  defp commit(from, result, data) do
    case persist(data) do
      :ok -> respond(from, result, data)
      {:error, _} -> unavailable(from)
    end
  end

  defp unavailable(from), do: {:stop_and_reply, :normal, [{:reply, from, {:error, :unavailable}}]}

  @doc false
  def rank(%{session_epoch: epoch, state: state}, pid),
    do: {epoch, state_rank(state), Atom.to_string(node(pid)), pid}

  defp state_rank(:attached), do: 2
  defp state_rank(:parked), do: 1
  defp state_rank(:draining), do: 0
  defp state_rank(:superseded), do: -1

  @impl true
  def handle_event({:call, from}, :info, state, data) do
    result =
      Map.take(data, [
        :principal,
        :topics,
        :generation,
        :bytes,
        :session_epoch,
        :forward_to,
        :wake,
        :wake_failures
      ])

    state =
      case state do
        {:handoff, original, _, _} -> original
        state -> state
      end

    respond(from, {:ok, Map.put(result, :state, state)})
  end

  # Freeze updates until the target confirms adoption. Postponed events run
  # on the original owner on failure, or follow its redirect on success.
  def handle_event({:call, from}, {:handoff, target, opts}, state, data) when state in @active do
    snapshot = snapshot(state, data)

    {_, ref} =
      spawn_monitor(fn ->
        exit({:adopted, SessionSup.adopt_handoff(target, snapshot, opts)})
      end)

    {:next_state, {:handoff, state, from, ref}, data}
  end

  def handle_event(:info, {:DOWN, ref, :process, _, reason}, {:handoff, state, from, ref}, data) do
    case reason do
      {:adopted, {:ok, pid} = result} ->
        forward(:draining, data, pid, [{:reply, from, result}])

      {:adopted, {:error, _} = error} ->
        {:next_state, state, data, [{:reply, from, error}]}

      _ ->
        {:next_state, state, data, [{:reply, from, {:error, :unavailable}}]}
    end
  end

  def handle_event(_, _, {:handoff, _, _, _}, _), do: {:keep_state_and_data, [:postpone]}

  def handle_event(:info, {ref, :join, _, peers}, state, %{pg_ref: ref} = data)
      when state in @active do
    announce(state, data, peers)
    :keep_state_and_data
  end

  def handle_event(:info, {ref, :leave, _, _}, _, %{pg_ref: ref}), do: :keep_state_and_data

  def handle_event(:cast, {:peer_announce, pid, %{pid: pid} = peer}, state, data)
      when state in @active do
    p = data.principal
    other = {peer.session_epoch, peer.state_rank, Atom.to_string(node(pid)), pid}

    if peer.tenant_id == p.tenant_id and peer.actor_id == p.actor_id and
         peer.actor_uid == Principal.actor_uid(p) and
         other > rank(%{session_epoch: data.session_epoch, state: state}, self()) do
      :gen_statem.cast(pid, {:handoff_state, snapshot(state, data)})
      forward(:superseded, data, pid, [])
    else
      :keep_state_and_data
    end
  end

  def handle_event(:cast, {:handoff_state, snapshot}, state, data) when state in @active do
    if same_owner?(snapshot.principal, data.principal) do
      next = merge_snapshot(data, snapshot)
      if persist(next) == :ok, do: {:keep_state, next}, else: {:stop, :unavailable}
    else
      :keep_state_and_data
    end
  end

  # A third node can supersede the winner before its transfer arrives.
  def handle_event(:cast, {:handoff_state, snapshot}, _, %{forward_to: pid}) when is_pid(pid) do
    :gen_statem.cast(pid, {:handoff_state, snapshot})
    :keep_state_and_data
  end

  def handle_event({:call, from}, {:adopt, snapshot}, state, data) when state in @active do
    if same_owner?(snapshot.principal, data.principal) do
      next = merge_snapshot(data, snapshot)
      next = %{next | session_epoch: max(next.session_epoch, snapshot.session_epoch)}
      announce(state, next)
      commit(from, {:ok, self()}, next)
    else
      respond(from, {:error, :not_found})
    end
  end

  def handle_event(:info, {:DOWN, ref, :process, _, _}, _, %{forward_ref: ref} = data)
      when is_reference(ref),
      do: {:keep_state, %{data | forward_to: nil, forward_ref: nil}}

  def handle_event({:call, from}, :detach, _, data) do
    leave(data)
    {:stop_and_reply, :normal, [{:reply, from, :ok}]}
  end

  def handle_event({:call, from}, next, state, data)
      when state in [:attached, :parked] and next in [:draining, :superseded] do
    forward(next, data, nil, [{:reply, from, :ok}])
  end

  def handle_event(:state_timeout, :stop, _, _), do: {:stop, :normal}

  def handle_event({:call, from}, {:attach, principal, stream, epoch}, state, data)
      when state in [:attached, :parked] do
    if same_owner?(data.principal, principal) and not Principal.expired?(principal) and
         epoch >= data.session_epoch do
      demonitor(data.monitor)
      demonitor(data.wake_ref)

      next = %{
        data
        | principal: principal,
          wake: :attached,
          wake_ref: nil,
          wake_failures: 0,
          session_epoch: epoch,
          generation: data.generation + 1,
          monitor: monitor(stream)
      }

      claimed =
        Enum.filter(
          data.topics,
          &(&1.source == :claimed and Policy.can_join_topic?(principal, &1, data.opts))
        )

      next = update_topics(next, claimed)
      if persist(next) == :ok do
        announce(:attached, next)
        {:next_state, :attached, next, [{:reply, from, {:ok, self()}}, expiry_timer(next)]}
      else
        unavailable(from)
      end
    else
      respond(from, {:error, :not_found})
    end
  end

  def handle_event({:call, from}, :park, :attached, data), do: parked(data, [{:reply, from, :ok}])

  def handle_event(:info, {:DOWN, ref, :process, _, _}, :attached, %{monitor: ref} = data),
    do: parked(data, [])

  def handle_event(
        :info,
        {:wake, generation, ref, result},
        :parked,
        %{generation: generation, wake_ref: ref} = data
      ) do
    demonitor(ref)
    wake_result(result, data)
  end

  def handle_event(:info, {:DOWN, ref, :process, _, _}, :parked, %{wake_ref: ref} = data)
      when is_reference(ref),
      do: wake_result({:error, :unavailable}, data)

  def handle_event({:timeout, :idle}, generation, :parked, %{generation: generation}),
    do: {:stop, :normal}

  def handle_event({:timeout, :expiry}, generation, _, %{generation: generation}),
    do: {:stop, :normal}

  def handle_event({:call, from}, {:unary, version, request}, state, data)
      when state in @active do
    if version > Policy.version(data.opts),
      do: respond(from, {:error, :policy_lagging}),
      else: dispatch(request, from, data)
  end

  def handle_event({:call, from}, request, state, data) when state in @active do
    dispatch(request, from, data)
  end

  def handle_event({:call, from}, request, _, %{forward_to: pid})
      when is_pid(pid) and
             elem(request, 0) in [
               :unary,
               :deliver,
               :reply,
               :inbox,
               :ack,
               :register,
               :cancel,
               :route,
               :topics,
               :expose,
               :unexpose
             ],
      do: respond(from, {:forward, pid})

  def handle_event({:call, from}, _, _, _), do: respond(from, {:error, :not_found})
  def handle_event(_, _, _, _), do: :keep_state_and_data

  defp announce(state, data) do
    p = data.principal
    announce(state, data, :pg.get_members(scope(data), {:actor, p.tenant_id, p.actor_id}))
  end

  defp announce(state, data, peers) do
    p = data.principal

    announcement = %{
      tenant_id: p.tenant_id,
      actor_id: p.actor_id,
      actor_uid: Principal.actor_uid(p),
      activation_id: Principal.activation_id(p),
      session_epoch: data.session_epoch,
      state_rank: state_rank(state),
      node: node(),
      pid: self()
    }

    for peer <- peers,
        peer != self(),
        do: :gen_statem.cast(peer, {:peer_announce, self(), announcement})
  end

  defp forward(state, data, pid, actions) do
    :pg.demonitor(scope(data), data.pg_ref)
    leave(data)
    demonitor(data.monitor)
    demonitor(data.wake_ref)

    next = %{
      data
      | forward_to: pid,
        forward_ref: monitor(pid),
        monitor: nil,
        wake_ref: nil,
        inbox: :queue.new(),
        backlog: [],
        bytes: 0,
        pending: %{},
        consumed: %{},
        routes: %{}
    }

    {:next_state, state, next, [{:state_timeout, data.opts[:grace_ms] || 1_000, :stop} | actions]}
  end

  defp snapshot(state, data) do
    data
    |> Map.take([:principal, :session_epoch, :topics, :pending, :consumed, :routes])
    |> Map.merge(%{state: state, inbox: :queue.from_list(entries(data))})
  end

  defp merge_snapshot(data, snapshot) do
    routes = Map.merge(snapshot.routes, data.routes)

    for id <- Map.keys(routes) -- Map.keys(data.routes),
        do: join(data, [{:route, data.principal.tenant_id, id}])

    claimed =
      for %{source: :claimed} = topic <- data.topics ++ snapshot.topics,
          Policy.can_join_topic?(data.principal, topic, data.opts),
          do: topic

    # VM monotonic clocks have unrelated origins. Consumption times use Unix
    # milliseconds so an ownership change does not reset the retry window.
    consumed = Map.merge(snapshot.consumed, data.consumed)
    pending = Map.merge(snapshot.pending, data.pending) |> Map.drop(Map.keys(consumed))

    messages =
      Enum.uniq_by(entries(data) ++ :queue.to_list(snapshot.inbox), fn {msg, _} -> msg.msg_id end)

    %{data | routes: routes, pending: pending, consumed: consumed}
    |> prune()
    |> update_topics(claimed)
    |> refill(messages)
  end

  # Keep already-admitted overflow in order during a merge. New admission
  # waits until acknowledgements bring both mailboxes below the limits.
  defp entries(data), do: :queue.to_list(data.inbox) ++ data.backlog

  defp refill(data, entries) do
    limits = data.opts[:config].limits

    {count, bytes} =
      Enum.reduce_while(entries, {0, 0}, fn {_, size}, {count, bytes} ->
        if count < limits.mailbox_max_msgs and bytes + size <= limits.mailbox_max_bytes,
          do: {:cont, {count + 1, bytes + size}},
          else: {:halt, {count, bytes}}
      end)

    {visible, backlog} = Enum.split(entries, count)
    %{data | inbox: :queue.from_list(visible), backlog: backlog, bytes: bytes}
  end

  defp parked(data, actions) do
    demonitor(data.monitor)
    announce(:parked, data)
    {:next_state, :parked, %{data | monitor: nil, wake: :idle}, [idle_timer(data) | actions]}
  end

  defp idle_timer(data),
    do: {{:timeout, :idle}, data.opts[:idle_ttl_ms] || 60_000, data.generation}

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
      Enum.split_with(entries(data), fn {msg, _} ->
        MapSet.member?(ids, msg.msg_id)
      end)

    commit(from, {:ok, length(removed)}, refill(data, kept))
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
    commit(from, {:ok, route}, put_in(data.routes[id], route))
  end

  defp dispatch({:unexpose, id}, from, data) do
    if Map.has_key?(data.routes, id) do
      :pg.leave(scope(data), {:route, data.principal.tenant_id, id}, self())
      commit(from, :ok, %{data | routes: Map.delete(data.routes, id)})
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
      commit(from, {:ok, %{msg_id: msg_id}}, next)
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
        commit(from, :ok, put_in(data.pending[id], expiry))
    end
  end

  defp dispatch({:cancel, id}, from, data),
    do: commit(from, :ok, %{data | pending: Map.delete(data.pending, id)})

  defp dispatch({:reply, sender, claims, payload}, from, data) do
    with true <- claims.origin_id == data.principal.actor_id,
         true <- claims.tenant_id == data.principal.tenant_id,
         true <- claims.origin_actor_uid == Principal.actor_uid(data.principal),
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
            consumed = Map.put(next.consumed, id, {hash, System.system_time(:millisecond)})

            commit(from, {:ok, :accepted}, %{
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
    cutoff = System.system_time(:millisecond) - (data.opts[:retry_window_ms] || 60_000)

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

    if data.backlog != [] or payload_bytes > limits.max_payload_bytes or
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
    key = {principal.tenant_id, binding.actor_uid, binding.activation_id}
    ref = Runtime.Wakes.request(data.opts, key, data.generation)
    %{data | wake: :pending, wake_ref: ref}
  end

  defp maybe_wake(data), do: data

  defp wake_result({:ok, _}, data),
    do: {:keep_state, %{data | wake: :sent, wake_ref: nil, wake_failures: 0}}

  defp wake_result(_, data) do
    failures = data.wake_failures + 1

    if failures >= data.opts[:config].limits.wake_failure_budget,
      do: {:stop, :normal},
      else: {:keep_state, %{data | wake: :idle, wake_ref: nil, wake_failures: failures}}
  end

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
