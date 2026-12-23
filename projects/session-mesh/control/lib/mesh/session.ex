defmodule Mesh.Session do
  @moduledoc """
  One live actor owns its inbox, outstanding asks and consumed reply IDs.
  Admission and consumption happen in the same state-machine event. No
  session waits on another session while handling an event.
  """
  @behaviour :gen_statem
  alias Mesh.{Policy, Principal, ReplyToken, RouteSync, Runtime, SessionSup, Topic}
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
  def owner(pid, principal, opts),
    do: call(pid, {:owner, principal, policy_version(opts), opts[:session_epoch]})

  def discover(pid, opts), do: unary(pid, {:discover}, opts)
  def mesh_inbox(pid), do: mesh_inbox(pid, :all, [])
  def mesh_inbox(pid, opts) when is_list(opts), do: mesh_inbox(pid, :all, opts)
  def mesh_inbox(pid, limit), do: mesh_inbox(pid, limit, [])
  def mesh_inbox(pid, limit, opts), do: unary(pid, {:inbox, limit}, opts)
  def ack(pid, ids, opts \\ []), do: unary(pid, {:ack, List.wrap(ids)}, opts)
  def set_topics(pid, topics, opts \\ []), do: unary(pid, {:topics, topics}, opts)
  def expose(pid, route, opts \\ []), do: unary(pid, {:expose, route}, opts)
  def unexpose(pid, id, opts \\ []), do: unary(pid, {:unexpose, id}, opts)
  def route(pid, id, principal, opts \\ []), do: unary(pid, {:route, id, principal}, opts)

  defp policy_version(opts), do: max(opts[:policy_version] || 0, Policy.version(opts))
  defp unary(pid, request, opts), do: call(pid, {:unary, policy_version(opts), request})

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
      ask_id = opts[:ask_id] || id()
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
          revision: 0,
          journal_id: id(),
          source_incarnation: id(),
          transfer_seq: 0,
          transfers: %{},
          idle_deadline: nil,
          used_until: %{},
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
             {:ok, data} <- persist(data) do
          join(data, [actor, uid, {:tenant, principal.tenant_id}])
          announce(state, data, peers)
          timers = if state == :parked, do: [idle_timer(data)], else: []
          {:ok, state, data, [expiry_timer(data) | timers]}
        else
          {:error, :stale_epoch} -> {:stop, :stale_epoch}
          {:error, _} -> {:stop, :unavailable}
        end
    end
  end

  defp mailbox(opts) do
    if opts[:config].adapters.mailbox_store.backend in [:disk, :postgres],
      do: opts[:mailbox_store] || Mailbox
  end

  defp restore(%{mailbox: nil} = data, snapshot), do: {:ok, adopt_snapshot(data, snapshot)}

  defp restore(%{principal: p} = data, snapshot) do
    case Mailbox.load(p.tenant_id, Principal.actor_uid(p), server: data.mailbox) do
      :not_found ->
        {:ok, adopt_snapshot(data, snapshot)}

      {:ok, saved} when data.session_epoch < saved.session_epoch ->
        {:error, :stale_epoch}

      {:ok, saved} ->
        data = %{
          data
          | revision: Map.get(saved, :revision, 0),
            journal_id: saved[:journal_id] || data.journal_id,
            transfers: saved[:transfers] || %{}
        }

        # Independent stores may have stale local copies. A shared journal,
        # however, can already contain acknowledgements newer than the transfer.
        cond do
          is_nil(snapshot) ->
            {:ok, merge_snapshot(data, Map.put(saved, :topics, []))}

          replay?(data, snapshot) ->
            next = merge_snapshot(data, Map.put(saved, :topics, []))
            {:ok, transfer_limits(next, snapshot)}

          newer_journal?(data, snapshot) ->
            next = merge_snapshot(data, Map.put(saved, :topics, []))
            {:ok, adopt_snapshot(next, snapshot)}

          true ->
            {:ok, adopt_snapshot(data, snapshot)}
        end

      error ->
        error
    end
  end

  defp persist(%{mailbox: nil} = data), do: {:ok, data}

  defp persist(%{principal: p} = data) do
    saved =
      data
      |> Map.take([
        :session_epoch, :revision, :journal_id, :pending, :consumed, :used_until, :routes, :transfers
      ])
      |> Map.put(:inbox, :queue.from_list(entries(data)))

    with :ok <- Mailbox.save(p.tenant_id, Principal.actor_uid(p), saved, server: data.mailbox) do
      {:ok, %{data | revision: data.revision + 1}}
    end
  end

  # Stop on an ambiguous write. The next attachment reads the committed
  # snapshot before accepting further deliveries or acknowledging a retry.
  defp commit(from, result, data, actions \\ []) do
    case persist(data) do
      {:ok, next} -> {:keep_state, next, [{:reply, from, result} | actions]}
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
  def handle_event({:call, _}, :info, {:handoff, _, :election, _}, _),
    do: {:keep_state_and_data, [:postpone]}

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
    transfer(state, data, from, &SessionSup.adopt_handoff(target, &1, opts))
  end

  def handle_event(:info, {:DOWN, ref, :process, _, reason}, {:handoff, state, from, ref}, data) do
    case {from, reason} do
      {:election, {:adopted, {:ok, pid}}} ->
        forward(:superseded, data, pid, [])

      {:election, _} ->
        # The winner failed before acknowledging. Keep serving the source
        # and ask the remaining peers to repeat the election.
        Process.send_after(self(), :reelect, 100)
        {:next_state, state, data}

      {_, {:adopted, {:ok, pid} = result}} ->
        forward(:draining, data, pid, [{:reply, from, result}])

      {_, {:adopted, {:error, _} = error}} ->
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

  def handle_event(:info, :reelect, state, data) when state in @active do
    p = data.principal
    for pid <- :pg.get_members(scope(data), {:actor, p.tenant_id, p.actor_id}), pid != self(),
        do: :gen_statem.cast(pid, {:announce_to, self()})

    :keep_state_and_data
  end

  def handle_event(:cast, {:announce_to, pid}, state, data) when state in @active do
    announce(state, data, [pid])
    :keep_state_and_data
  end

  def handle_event(:cast, {:peer_announce, pid, %{pid: pid} = peer}, state, data)
      when state in @active do
    p = data.principal
    other = {peer.session_epoch, peer.state_rank, Atom.to_string(node(pid)), pid}

    if peer.tenant_id == p.tenant_id and peer.actor_id == p.actor_id and
         peer.actor_uid == Principal.actor_uid(p) and
         other > rank(%{session_epoch: data.session_epoch, state: state}, self()) do
      # The monitor reports a dead or disconnected winner. Avoid an ambiguous
      # call timeout followed by a different transfer sequence for the same data.
      transfer(state, data, :election, &call(pid, {:adopt, &1}, @max_hops, :infinity))
    else
      :keep_state_and_data
    end
  end

  def handle_event({:call, from}, {:adopt, snapshot}, state, data) when state in @active do
    cond do
      not same_owner?(snapshot.principal, data.principal) ->
        respond(from, {:error, :not_found})

      replay?(data, snapshot) ->
        respond(from, {:ok, self()})

      true ->
        next = adopt_snapshot(data, snapshot)
        next = %{next | session_epoch: max(next.session_epoch, snapshot.session_epoch)}
        timers = if state == :parked, do: [idle_timer(next)], else: []
        announce(state, next)
        commit(from, {:ok, self()}, next, timers)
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

  def handle_event({:call, from}, {:owner, principal, version, epoch}, :attached, data) do
    cond do
      not current_owner?(data, principal) -> respond(from, {:error, :not_found})
      is_integer(epoch) and epoch < data.session_epoch -> respond(from, {:error, :stale_epoch})
      principal == data.principal -> respond(from, {:ok, self()})
      version > Policy.version(data.opts) -> respond(from, {:error, :policy_lag})
      true ->
        next = refresh(data, principal)
        {:keep_state, next, [{:reply, from, {:ok, self()}}, expiry_timer(next)]}
    end
  end

  def handle_event({:call, from}, {:attach, principal, _, epoch}, state, data)
      when state in @active and epoch < data.session_epoch do
    error = if same_owner?(data.principal, principal), do: :stale_epoch, else: :not_found
    respond(from, {:error, error})
  end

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
          idle_deadline: nil,
          wake_ref: nil,
          wake_failures: 0,
          session_epoch: epoch,
          generation: data.generation + 1,
          monitor: monitor(stream)
      }

      case persist(refresh(next, principal)) do
        {:ok, next} ->
          announce(:attached, next)
          {:next_state, :attached, next, [{:reply, from, {:ok, self()}}, expiry_timer(next)]}

        {:error, _} ->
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
    if version > Policy.version(data.opts) do
      reason =
        if elem(request, 0) in [:discover, :topics, :inbox, :ack, :expose, :unexpose],
          do: :policy_lag,
          else: :policy_lagging

      respond(from, {:error, reason})
    else
      dispatch(request, from, data)
    end
  end

  def handle_event({:call, from}, request, state, data) when state in @active do
    dispatch(request, from, data)
  end

  def handle_event({:call, from}, request, _, %{forward_to: pid})
      when is_pid(pid) and
             elem(request, 0) in [
               :unary,
               :adopt,
               :owner,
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

  defp transfer(state, data, from, adopt) do
    data = %{data | transfer_seq: data.transfer_seq + 1}
    snapshot =
      data
      |> Map.take([
        :principal, :session_epoch, :topics, :pending, :consumed, :used_until, :routes,
        :source_incarnation, :transfer_seq, :transfers, :idle_deadline, :wake_failures,
        :journal_id, :revision
      ])
      |> Map.merge(%{state: state, inbox: :queue.from_list(entries(data))})

    {_, ref} = spawn_monitor(fn -> exit({:adopted, adopt.(snapshot)}) end)
    {:next_state, {:handoff, state, from, ref}, data}
  end

  defp newer_journal?(data, snapshot),
    do: data.mailbox != nil and snapshot[:journal_id] == data.journal_id and
          data.revision > snapshot.revision

  defp transfer_id(%{source_incarnation: source, transfer_seq: seq}), do: {source, seq}

  # Old senders have no sequence. Deduplicate an exact retry during a rolling upgrade.
  defp transfer_id(snapshot),
    do: {:crypto.hash(:sha256, :erlang.term_to_binary(snapshot, [:deterministic])), 0}

  defp replay?(data, snapshot) do
    {source, seq} = transfer_id(snapshot)
    Map.get(data.transfers, source, -1) >= seq
  end

  defp adopt_snapshot(data, nil), do: data

  defp adopt_snapshot(data, snapshot) do
    {source, seq} = transfer_id(snapshot)
    transfers = Map.merge(data.transfers, snapshot[:transfers] || %{}, fn _, a, b -> max(a, b) end)
    next = transfer_limits(%{data | transfers: Map.put(transfers, source, seq)}, snapshot)

    if newer_journal?(data, snapshot) do
      # A new attachment already loaded this writer's state. Only transfer
      # volatile topic claims, never an older copy of the persisted inbox.
      merge_snapshot(next, %{snapshot | routes: %{}, pending: %{}, consumed: %{}, inbox: :queue.new()})
    else
      merge_snapshot(next, snapshot)
    end
  end

  defp transfer_limits(data, snapshot) do
    deadlines = Enum.reject([data.idle_deadline, snapshot[:idle_deadline]], &is_nil/1)
    deadline = Enum.min(deadlines, fn -> nil end)
    failures = max(data.wake_failures, snapshot[:wake_failures] || 0)
    %{data | idle_deadline: deadline, wake_failures: failures}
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
    used = Map.merge(snapshot[:used_until] || %{}, data.used_until, fn _, a, b -> max(a, b) end)

    pending =
      Map.merge(snapshot.pending, data.pending)
      |> Map.drop(Map.keys(consumed))
      |> Map.drop(Map.keys(used))

    messages =
      Enum.uniq_by(entries(data) ++ :queue.to_list(snapshot.inbox), fn {msg, _} -> msg.msg_id end)

    %{data | routes: routes, pending: pending, consumed: consumed, used_until: used}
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
    data = %{data | idle_deadline: new_idle_deadline(data)}
    announce(:parked, data)
    {:next_state, :parked, %{data | monitor: nil, wake: :idle}, [idle_timer(data) | actions]}
  end

  defp new_idle_deadline(data),
    do: System.system_time(:millisecond) + (data.opts[:idle_ttl_ms] || 60_000)

  defp idle_timer(data) do
    deadline = data.idle_deadline || new_idle_deadline(data)
    {{:timeout, :idle}, max(0, deadline - System.system_time(:millisecond)), data.generation}
  end

  defp expiry_timer(data) do
    remaining = DateTime.diff(data.principal.expires_at, DateTime.utc_now(), :millisecond)
    {{:timeout, :expiry}, max(0, remaining), data.generation}
  end

  defp monitor(nil), do: nil
  defp monitor(stream), do: Process.monitor(stream)
  defp demonitor(nil), do: :ok
  defp demonitor(ref), do: Process.demonitor(ref, [:flush])

  defp dispatch({:discover}, from, data),
    do: respond(from, {:ok, Map.take(data, [:principal, :topics])})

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
    id = Mesh.Ingress.Hostname.mint_route_id()
    route = Map.put(route, :route_id, id)

    with :ok <- sync_route(data, {:publish, route}) do
      case persist(put_in(data.routes[id], route)) do
        {:ok, next} ->
          join(data, [{:route, data.principal.tenant_id, id}])
          respond(from, {:ok, route}, next)

        {:error, _} ->
          sync_route(data, {:revoke, id})
          unavailable(from)
      end
    else
      error -> respond(from, error)
    end
  end

  defp dispatch({:unexpose, id}, from, data) do
    with true <- Map.has_key?(data.routes, id),
         :ok <- sync_route(data, {:revoke, id}) do
      :pg.leave(scope(data), {:route, data.principal.tenant_id, id}, self())
      commit(from, :ok, %{data | routes: Map.delete(data.routes, id)})
    else
      false -> respond(from, {:error, :not_found})
      error -> respond(from, error)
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
    with true <- is_nil(expected) or current_owner?(data, expected),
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
      not current_owner?(data, sender) or Map.has_key?(data.used_until, id) or
          Map.has_key?(data.pending, id) ->
        respond(from, {:error, :not_found})

      map_size(data.pending) >= data.opts[:config].limits.mailbox_max_msgs ->
        respond(from, {:error, :overloaded})

      true ->
        next = refresh(data, sender)
        commit(from, :ok, put_in(next.pending[id], expiry), [expiry_timer(next)])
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

  defp sync_route(data, operation) do
    server = data.opts[:route_sync] || RouteSync

    if GenServer.whereis(server) do
      p = data.principal

      result =
        case operation do
          {:publish, route} ->
            # The endpoint is a runtime selector, never a caller-supplied upstream URL.
            grant = %{
              route_id: route.route_id,
              tenant_id: p.tenant_id,
              shard: data.opts[:shard] || "a",
              owner_actor_id: p.actor_id,
              owner_actor_uid: Principal.actor_uid(p),
              activation_id: Principal.activation_id(p),
              owner_zone: p.zone,
              endpoint_name: route.endpoint,
              allow_principals: route[:allow_principals] || [],
              allow_groups: route[:allow_groups] || []
            }

            RouteSync.put_route(grant, route_sync: server)

          {:revoke, id} ->
            RouteSync.revoke_route(p.tenant_id, id, route_sync: server)
        end

      case result do
        {:ok, _} -> :ok
        error -> error
      end
    else
      :ok
    end
  catch
    :exit, _ -> {:error, :unavailable}
  end

  defp consume(data, from, id, hash, sender, payload) do
    case {Map.has_key?(data.pending, id), Map.get(data.consumed, id)} do
      {true, nil} ->
        case enqueue(data, sender, payload, nil, nil, id) do
          {:ok, next, _} ->
            consumed = Map.put(next.consumed, id, {hash, System.system_time(:millisecond)})

            next = %{
              next
              | pending: Map.delete(next.pending, id),
                used_until: Map.put(next.used_until, id, next.pending[id]),
                consumed: consumed
            }

            case persist(next) do
              {:ok, saved} ->
                :telemetry.execute([:mesh, :session, :reply_accepted], %{count: 1}, %{
                  tenant_id: saved.principal.tenant_id,
                  ask_id: id
                })

                respond(from, {:ok, :accepted}, saved)

              {:error, _} ->
                unavailable(from)
            end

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
        used_until: Map.reject(data.used_until, fn {_, expiry} -> expiry <= now end),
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

  defp current_owner?(%{principal: owner}, principal) do
    same_owner?(owner, principal) and owner.zone == principal.zone and
      Principal.activation_id(owner) == Principal.activation_id(principal) and
      not Principal.expired?(principal)
  end

  defp refresh(data, principal) do
    claimed =
      Enum.filter(data.topics, fn topic ->
        topic.source == :claimed and Policy.can_join_topic?(principal, topic, data.opts)
      end)

    update_topics(%{data | principal: principal}, claimed)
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
