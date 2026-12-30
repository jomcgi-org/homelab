defmodule Mesh.Session do
  @moduledoc """
  One live actor owns its inbox, outstanding asks and consumed reply IDs.
  Admission and consumption happen in the same state-machine event. No
  session waits on another session while handling an event.
  """
  @behaviour :gen_statem
  alias Mesh.{Policy, Principal, ReplyToken, RouteSync, Runtime, SessionSup, Topic}
  alias Mesh.Ingress.Hostname
  alias Mesh.Store.Mailbox

  def child_spec(arg),
    do: %{id: __MODULE__, start: {__MODULE__, :start_link, [arg]}, restart: :temporary}

  @max_hops 3
  @mint_attempts 4
  @active [:attached, :parked]

  def start_link(opts, args) do
    :gen_statem.start_link(__MODULE__, {opts, args}, [])
  end

  def info(pid), do: call(pid, :info)

  def reattach(pid, principal, stream \\ nil, epoch \\ 0, lease \\ nil),
    do: call(pid, {:attach, principal, stream, epoch, lease})

  @spec handoff_to_node(pid(), node(), keyword()) :: {:ok, pid()} | {:error, term()}
  def handoff_to_node(pid, target, opts) when node(pid) != target do
    call(pid, {:handoff, target, opts}, @max_hops, (opts[:timeout_ms] || 5_000) + 1_000)
  end

  def handoff_to_node(_, _, _), do: {:error, :invalid_target}

  @doc false
  def adopt(pid, snapshot), do: call(pid, {:adopt, snapshot})

  def park(pid), do: call(pid, :park)
  def park(pid, principal, args, opts), do: unary(pid, {:park, principal, args}, opts)
  def detach(pid), do: call(pid, :detach)
  def detach(pid, principal, opts), do: unary(pid, {:detach, principal, opts[:session_epoch]}, opts)
  def drain(pid), do: call(pid, :draining)
  def supersede(pid), do: call(pid, :superseded)
  def owner(pid, principal, opts),
    do: call(pid, {:owner, principal, policy_version(opts), opts[:session_epoch], opts[:mcp_activity]})

  def discover(pid, opts) do
    # An advertised version cannot substitute for the snapshot that will
    # actually authorize the caller's discovery result.
    version = Policy.version(opts)

    if opts[:policy_version] in [nil, version],
      do: call(pid, {:unary, version, {:discover}}),
      else: {:error, :policy_lagging}
  end

  def mesh_inbox(pid), do: mesh_inbox(pid, :all, [])
  def mesh_inbox(pid, opts) when is_list(opts), do: mesh_inbox(pid, :all, opts)
  def mesh_inbox(pid, limit), do: mesh_inbox(pid, limit, [])
  def mesh_inbox(pid, limit, opts),
    do: unary(pid, {:inbox, limit, opts[:mcp_activity] == true}, opts)

  @doc "Count the messages of a session that is attached or in the grace window of its park."
  def arrivals(pid, principal, opts), do: unary(pid, {:arrivals, principal}, opts)
  def ack(pid, ids, opts \\ []), do: unary(pid, {:ack, List.wrap(ids)}, opts)
  def set_topics(pid, topics, opts \\ []), do: unary(pid, {:topics, topics}, opts)
  def expose(pid, route, opts \\ []), do: unary(pid, {:expose, route}, opts)
  def unexpose(pid, id, opts \\ []), do: unary(pid, {:unexpose, id}, opts)
  def route(pid, id, principal, opts \\ []), do: unary(pid, {:route, id, principal}, opts)

  defp policy_version(opts), do: max(opts[:policy_version] || 0, Policy.version(opts))
  defp unary(pid, request, opts), do: call(pid, {:unary, policy_version(opts), request})

  def notify(sender, target, payload, opts) do
    with {:ok, pid} <- SessionSup.lookup({:actor, sender.tenant_id, target}, opts),
         {:ok, hops} <- outgoing_hops(opts[:sender_session], sender, opts) do
      result = unary(pid, {:deliver, sender, :notify, payload, opts[:topic], nil, nil, hops}, opts)
      if match?({:ok, _}, result) and opts[:sender_session] != nil,
        do: unary(opts[:sender_session], {:sent, sender}, opts)

      result
    end
  end

  # MCP passes the verified owner. Internal senders can originate notifications
  # without an attached session. Never accept a hop count from the payload.
  defp outgoing_hops(nil, _, _), do: {:ok, 0}
  defp outgoing_hops(pid, sender, opts), do: unary(pid, {:outgoing_hops, sender}, opts)

  def ask(owner, sender, target, payload, opts) do
    with {:ok, pid} <- SessionSup.lookup({:actor, sender.tenant_id, target}, opts),
         {:ok, %{principal: recipient}} <- info(pid),
         :ok <- authorize(sender, recipient, :ask, opts),
         :ok <- check_payload(payload, opts[:config].limits),
         {:ok, hops} <- outgoing_hops(owner, sender, opts) do
      ask_id = opts[:ask_id] || id()
      expiry = System.system_time(:second) + (opts[:timeout_s] || 60)

      claims = %{
        tenant_id: sender.tenant_id,
        origin_id: sender.actor_id,
        origin_actor_uid: Principal.actor_uid(sender),
        ask_id: ask_id,
        replier_actor_id: recipient.actor_id,
        replier_actor_uid: Principal.actor_uid(recipient),
        hop_count: hops,
        expiry: expiry
      }

      with {:ok, token} <- ReplyToken.mint(claims, opts),
           :ok <- unary(owner, {:register, sender, ask_id, expiry}, opts) do
        case unary(pid, {:deliver, sender, :ask, payload, opts[:topic], token, recipient, hops}, opts) do
          {:ok, _} ->
            unary(owner, {:sent, sender}, opts)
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
      result = unary(pid, {:reply, sender, claims, payload}, opts)

      if result == {:ok, :accepted} and opts[:sender_session] != nil do
        unary(opts[:sender_session], {:replied, sender, token, substantive?(payload)}, opts)
      end

      result
    else
      _ -> {:error, :not_found}
    end
  end

  defp substantive?(text) when is_binary(text), do: String.trim(text) != ""
  defp substantive?(payload), do: payload not in [nil, %{}, []]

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
  def init({opts, {principal, stream, epoch, snapshot, lease}}) do
    scope = opts[:pg] || :mesh_pg
    actor = {:actor, principal.tenant_id, principal.actor_id}
    uid = {:actor_uid, principal.tenant_id, Principal.actor_uid(principal)}
    {ref, peers} = :pg.monitor(scope, actor)
    retained = if snapshot && snapshot.state == :parked, do: snapshot[:parked_until]

    # DynamicSupervisor serializes starts. Close the race between two
    # concurrent local lookups, while allowing a remote duplicate to elect.
    cond do
      pid = Enum.find(peers, &(node(&1) == node())) ->
        {:stop, {:already_started, pid}}

      :pg.get_local_members(scope, uid) != [] or
          (is_nil(retained) and Principal.expired?(principal)) or
          (is_integer(retained) and retained <= System.system_time(:millisecond)) ->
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
          transfer_digest: nil,
          acked_ids: %{},
          transfers: %{},
          idle_deadline: nil,
          parked_until: nil,
          suspend_at: nil,
          suspend_ref: nil,
          wake_history: [],
          empty_wakes: 0,
          woke: false,
          followup_hops: 0,
          followup_until: nil,
          empty_until: nil,
          suspended_at: nil,
          retry_at: nil,
          attach_until: nil,
          http_lease_ms: lease,
          http_deadline: snapshot && snapshot[:http_deadline],
          used_until: %{},
          pg_ref: ref,
          forward_to: nil,
          forward_ref: nil,
          monitor: monitor(stream),
          wake: if(state == :parked, do: :idle, else: :attached),
          wake_failures: 0,
          wake_ref: nil,
          wake_target: nil,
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
          if state == :parked do
            {:ok, state, data, park_timers(data)}
          else
            {data, timers} = http_timer(data)
            {:ok, state, data, [expiry_timer(data) | timers]}
          end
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

  # Claim precisely the scanned revision. A concurrent attach, delete or
  # hydration wins the store comparison before this process joins the actor.
  defp restore(data, %{hydrate: true} = saved) do
    data = Map.merge(data, Map.take(saved, [:journal_id, :revision, :transfers]))
    restored = data |> transfer_limits(saved) |> merge_snapshot(saved)

    # Earlier snapshots recorded failed attempts without a retry deadline.
    if restored.wake == :idle and restored.wake_failures > 0 and is_nil(restored.retry_at),
      do: {:ok, %{restored | retry_at: now_ms()}},
      else: {:ok, restored}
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
            transfers: saved[:transfers] || %{},
            acked_ids: saved[:acked_ids] || %{},
            wake_history: saved[:wake_history] || [],
            empty_wakes: saved[:empty_wakes] || 0,
            woke: saved[:woke] || saved[:wake] in [:sent, :pending],
            empty_until: saved[:empty_until],
            followup_until: saved[:followup_until],
            followup_hops: inherited_hops(data, saved)
        }

        # Independent stores may have stale local copies. A shared journal,
        # however, can already contain acknowledgements newer than the transfer.
        cond do
          is_nil(snapshot) ->
            {:ok, merge_snapshot(data, Map.put_new(saved, :topics, []))}

          replay?(data, snapshot) ->
            next = merge_snapshot(data, Map.put_new(saved, :topics, []))
            {:ok, transfer_limits(next, snapshot)}

          newer_journal?(data, snapshot) ->
            next = merge_snapshot(data, Map.put_new(saved, :topics, []))
            {:ok, adopt_snapshot(next, snapshot)}

          true ->
            {:ok, adopt_snapshot(data, snapshot)}
        end

      error ->
        error
    end
  end

  defp persist(data) do
    with {:ok, saved} <- save(data), do: {:ok, start_reserved_wake(saved)}
  end

  defp save(%{mailbox: nil} = data), do: {:ok, data}

  defp save(%{principal: p} = data) do
    saved =
      data
      |> Map.take([
        :session_epoch, :revision, :journal_id, :pending, :consumed, :used_until, :routes, :transfers,
        :acked_ids, :principal, :topics, :parked_until, :idle_deadline, :suspend_at,
        :wake, :wake_target, :wake_failures, :wake_history, :empty_wakes, :woke, :followup_hops, :followup_until,
        :empty_until, :suspended_at, :retry_at, :attach_until
      ])
      |> Map.put(:state, if(data.parked_until, do: :parked, else: :attached))
      |> Map.put(:inbox, :queue.from_list(entries(data)))

    with :ok <- Mailbox.save(p.tenant_id, Principal.actor_uid(p), saved, server: data.mailbox) do
      {:ok, %{data | revision: data.revision + 1}}
    end
  catch
    :exit, _ -> {:error, :unavailable}
  end

  # Stop on an ambiguous write. The next attachment reads the committed
  # snapshot before accepting further deliveries or acknowledging a retry.
  defp commit(from, result, data, actions \\ []) do
    case persist(data) do
      {:ok, next} -> {:keep_state, next, [{:reply, from, result} | cancel_grace(next, actions)]}
      {:error, _} -> unavailable(from)
    end
  end

  defp cancel_grace(%{wake: :awake} = data, actions),
    do: [{{:timeout, :suspend}, :cancel} | wake_timer(data) ++ actions]

  defp cancel_grace(_, actions), do: actions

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
        :wake_failures,
        :parked_until,
        :empty_wakes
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
        timers = if state == :parked, do: park_timers(next), else: []
        announce(state, next)
        commit(from, {:ok, self()}, next, timers)
    end
  end

  def handle_event(:info, {:DOWN, ref, :process, _, _}, _, %{forward_ref: ref} = data)
      when is_reference(ref),
      do: {:keep_state, %{data | forward_to: nil, forward_ref: nil}}

  def handle_event({:call, from}, :detach, state, data) when state in @active,
    do: detach_owner(from, data)

  def handle_event({:call, from}, :detach, _, _),
    do: {:stop_and_reply, :normal, [{:reply, from, :ok}]}

  def handle_event({:call, from}, next, state, data)
      when state in [:attached, :parked] and next in [:draining, :superseded] do
    forward(next, data, nil, [{:reply, from, :ok}])
  end

  def handle_event(:state_timeout, :stop, _, _), do: {:stop, :normal}

  def handle_event({:call, from}, {:owner, principal, version, epoch, activity}, :attached, data) do
    cond do
      not current_owner?(data, principal) -> respond(from, {:error, :not_found})
      is_integer(epoch) and epoch < data.session_epoch -> respond(from, {:error, :stale_epoch})
      principal != data.principal and version > Policy.version(data.opts) ->
        respond(from, {:error, :policy_lag})

      true ->
        next = if principal == data.principal, do: data, else: refresh(data, principal)
        {next, timers} =
          if activity, do: http_timer(%{next | http_deadline: nil}), else: {next, []}

        {:keep_state, next, [{:reply, from, {:ok, self()}}, expiry_timer(next) | timers]}
    end
  end

  def handle_event({:call, from}, {:attach, principal, _, epoch, _}, state, data)
      when state in @active and epoch < data.session_epoch do
    error = if same_owner?(data.principal, principal), do: :stale_epoch, else: :not_found
    respond(from, {:error, error})
  end

  # Do not let a heartbeat for the suspending activation discard a queued wake.
  def handle_event({:call, from}, {:attach, principal, _, _, _}, :parked,
        %{suspend_ref: ref, principal: %{runtime_binding: binding}} = data)
      when is_reference(ref) and principal.runtime_binding.activation_id == binding.activation_id do
    reason = if current_owner?(data, principal), do: :overloaded, else: :not_found
    respond(from, {:error, reason})
  end

  def handle_event({:call, from}, {:attach, principal, stream, epoch, lease}, state, data)
      when state in [:attached, :parked] do
    if same_owner?(data.principal, principal) and not Principal.expired?(principal) and
         epoch >= data.session_epoch do
      demonitor(data.monitor)
      demonitor(data.wake_ref)
      demonitor(data.suspend_ref)

      next = %{
        data
        | principal: principal,
          wake: :attached,
          followup_hops: if(same_activation?(data.principal, principal), do: active_hops(data), else: 0),
          retry_at: nil,
          attach_until: nil,
          suspended_at: nil,
          woke: data.woke or data.wake in [:sent, :pending],
          parked_until: nil,
          suspend_at: nil,
          suspend_ref: nil,
          idle_deadline: nil,
          http_lease_ms: lease,
          http_deadline: nil,
          wake_ref: nil,
          wake_target: nil,
          wake_failures: 0,
          session_epoch: epoch,
          generation: data.generation + 1,
          monitor: monitor(stream)
      }

      case persist(refresh(next, principal)) do
        {:ok, next} ->
          announce(:attached, next)
          {next, timers} = http_timer(next)
          {:next_state, :attached, next,
           [{:reply, from, {:ok, self()}}, {{:timeout, :idle}, :cancel},
            {{:timeout, :wake}, :cancel}, {{:timeout, :suspend}, :cancel}, expiry_timer(next) | timers]}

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

  def handle_event(
        {:timeout, :http},
        {generation, deadline},
        :attached,
        %{generation: generation, http_deadline: deadline, monitor: nil} = data
      ),
      do: parked(data, [])

  def handle_event({:timeout, :suspend}, deadline, :parked,
        %{suspend_at: deadline, suspend_ref: nil} = data) when is_integer(deadline) do
    if :queue.is_empty(data.inbox) and data.backlog == [] do
      # Fence a timer from an old replica against a newer journal revision.
      case save(data) do
        {:ok, saved} ->
          {tenant, uid, activation} = wake_key(saved.principal)
          opts = Keyword.take(saved.opts, [:provisioner])

          {_, ref} =
            spawn_monitor(fn ->
              exit({:suspended, Mesh.Provisioner.suspend(tenant, uid, activation, opts)})
            end)

          {:keep_state, %{saved | suspend_ref: ref}}

        {:error, _} ->
          {:stop, :normal}
      end
    else
      :keep_state_and_data
    end
  end

  def handle_event(:info, {:DOWN, ref, :process, _, result}, :parked, %{suspend_ref: ref} = data)
      when is_reference(ref) do
    if not match?({:suspended, {:ok, _}}, result) do
      Mesh.Metrics.inc(:session_mesh_suspend_failures_total, %{}, 1, metrics_table: data.opts[:metrics_table])
    end

    save_parked(%{data | suspend_ref: nil, suspend_at: nil, suspended_at: now_ms()})
  end

  def handle_event({:timeout, :wake}, :attach, :parked, %{wake: :awake} = data),
    do: save_parked(%{data | wake: :idle, suspend_at: nil, attach_until: nil, retry_at: now_ms()})

  def handle_event({:timeout, :wake}, :attach, :parked, %{wake: :sent} = data),
    do: wake_failed(data)

  def handle_event({:timeout, :wake}, :retry, :parked, %{wake: :idle} = data) do
    if :queue.is_empty(data.inbox) and data.backlog == [] do
      :keep_state_and_data
    else
      case maybe_wake(data) do
        {:ok, next} ->
          save_parked(next)

        {:error, _} ->
          # The hourly quota or shared runtime may still block admission.
          delay = data.opts[:config].limits.wake_retry_max_ms
          {:keep_state_and_data, [{{:timeout, :wake}, delay, :retry}]}
      end
    end
  end

  def handle_event(
        {:timeout, :idle},
        generation,
        :parked,
        %{generation: generation, idle_deadline: nil, parked_until: until} = data
      )
      when is_integer(until),
      do: retire(data)

  def handle_event({:timeout, :idle}, generation, :parked, %{generation: generation}),
    do: {:stop, :normal}

  def handle_event({:timeout, :expiry}, generation, :attached, %{generation: generation}),
    do: {:stop, :normal}

  def handle_event({:call, from}, {:unary, version, request}, state, data)
      when state in @active do
    local = Policy.version(data.opts)

    if version > local or (request == {:discover} and version != local) do
      reason =
        if elem(request, 0) in [:topics, :inbox, :ack, :expose, :unexpose],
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
    snapshot =
      data
      |> Map.take([
        :principal, :session_epoch, :topics, :pending, :consumed, :used_until, :routes,
        :source_incarnation, :transfers, :acked_ids, :idle_deadline,
        :wake, :wake_target, :wake_failures, :parked_until, :suspend_at,
        :wake_history, :empty_wakes, :woke, :followup_hops, :followup_until,
        :empty_until, :suspended_at, :retry_at, :attach_until,
        :journal_id, :revision, :http_lease_ms, :http_deadline
      ])
      |> Map.merge(%{state: state, inbox: :queue.from_list(entries(data))})

    # A disconnect can lose the reply after adoption committed. Only new
    # source state warrants a new sequence, even if the target PID changed.
    digest = :crypto.hash(:sha256, :erlang.term_to_iovec(snapshot, [:deterministic]))
    seq = if digest == data.transfer_digest, do: data.transfer_seq, else: data.transfer_seq + 1
    data = %{data | transfer_seq: seq, transfer_digest: digest}
    snapshot = Map.put(snapshot, :transfer_seq, seq)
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
    history = Enum.uniq(data.wake_history ++ (snapshot[:wake_history] || []))
    data = %{data | idle_deadline: deadline, wake_failures: failures, wake_history: history,
      empty_wakes: max(data.empty_wakes, snapshot[:empty_wakes] || 0),
      empty_until: later(data.empty_until, snapshot[:empty_until]),
      followup_hops: max(active_hops(data), inherited_hops(data, snapshot)),
      followup_until: later(data.followup_until, snapshot[:followup_until]),
      woke: data.woke or snapshot[:woke] == true}

    data =
      if data.wake != :attached and snapshot.state == :parked and is_nil(data.parked_until) do
        %{data | parked_until: snapshot[:parked_until], suspend_at: snapshot[:suspend_at],
          suspended_at: snapshot[:suspended_at], retry_at: snapshot[:retry_at]}
      else
        data
      end

    # A monitor belongs to its source process. Rejoin the idempotent wake
    # for this activation, without resetting a parked winner's own attempt.
    target = snapshot[:wake_target]

    cond do
      data.wake == :attached ->
        data

      snapshot[:wake] == :pending ->
        # Only wake the destination's verified activation if it has changed.
        if data.wake == :idle,
          do: %{data | wake: :pending, wake_target: wake_key(data.principal), suspend_at: nil},
          else: data

      snapshot[:wake] == :awake and data.wake == :idle ->
        await_grace_attach(data, snapshot[:attach_until])

      snapshot[:wake] == :idle and data.wake == :idle and not is_nil(target) and
          target == wake_key(data.principal) and is_nil(data.wake_target) ->
        %{data | wake_target: target, retry_at: snapshot[:retry_at] || now_ms()}

      snapshot[:wake] == :sent and snapshot.session_epoch >= data.session_epoch and
          not is_nil(target) and target == wake_key(data.principal) ->
        demonitor(data.wake_ref)
        %{data | wake: :sent, wake_target: target, wake_ref: nil,
          attach_until: snapshot[:attach_until] || now_ms() + data.opts[:config].limits.wake_attach_timeout_ms}

      true ->
        data
    end
  end

  defp merge_snapshot(data, snapshot) do
    routes = Map.merge(snapshot.routes, data.routes)

    for id <- Map.keys(routes) -- Map.keys(data.routes),
        do: join(data, [{:route, data.principal.tenant_id, id}])

    claimed =
      for %{source: :claimed} = topic <- data.topics ++ snapshot.topics,
          Policy.topic_allowed?(data.principal, topic, data.opts),
          do: topic

    # VM monotonic clocks have unrelated origins. Consumption times use Unix
    # milliseconds so an ownership change does not reset the retry window.
    consumed = Map.merge(snapshot.consumed, data.consumed)
    used = Map.merge(snapshot[:used_until] || %{}, data.used_until, fn _, a, b -> max(a, b) end)

    pending =
      Map.merge(snapshot.pending, data.pending)
      |> Map.drop(Map.keys(consumed))
      |> Map.drop(Map.keys(used))

    acked = Map.merge(data.acked_ids, snapshot[:acked_ids] || %{}, fn _, a, b -> max(a, b) end)

    messages =
      (entries(data) ++ :queue.to_list(snapshot.inbox))
      |> Enum.reject(fn {msg, _} -> Map.has_key?(acked, msg.msg_id) end)
      |> Enum.uniq_by(fn {msg, _} -> msg.msg_id end)

    %{data | routes: routes, pending: pending, consumed: consumed, used_until: used,
      acked_ids: trim_acks(acked, data)}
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
    enter_park(%{data | idle_deadline: new_idle_deadline(data), parked_until: nil}, actions)
  end

  defp self_park(data, from, args) do
    count = :queue.len(data.inbox) + length(data.backlog)

    cond do
      count > 0 ->
        respond(from, {:ok, %{state: "inbox_pending", pending_count: count}})

      not bound?(data.principal) ->
        respond(from, {:error, :forbidden})

      true ->
        zone = Mesh.Config.wake_limits(data.opts[:config], data.principal.zone)
        grace = (args["grace_ms"] || 30_000) |> max(0) |> min(zone.grace_ms)
        ttl = (args["parked_ttl_s"] || zone.parked_ttl_s) |> max(1) |> min(zone.parked_ttl_s)
        now = System.system_time(:millisecond)
        deadline = now + ttl * 1_000
        result = {:ok, %{state: "parked", parked_until: deadline}}
        data = %{data | followup_hops: 0, followup_until: nil}
        enter_park(%{data | idle_deadline: nil, parked_until: deadline, suspend_at: now + grace}, [
          {:reply, from, result}
        ])
    end
  end

  defp enter_park(data, actions) do
    demonitor(data.monitor)
    empty = if data.woke, do: data.empty_wakes + 1, else: data.empty_wakes
    limits = data.opts[:config].limits
    until = if empty >= limits.wake_failure_budget,
      do: data.empty_until || now_ms() + limits.empty_wake_cooldown_ms

    next = %{data | monitor: nil, http_deadline: nil, wake: :idle, woke: false,
      empty_wakes: empty, empty_until: until}

    case persist(next) do
      {:ok, saved} ->
        if data.woke and empty == data.opts[:config].limits.wake_failure_budget do
          Mesh.Metrics.inc(:session_mesh_empty_wake_trips_total, %{}, 1, metrics_table: data.opts[:metrics_table])
        end
        announce(:parked, saved)
        {:next_state, :parked, saved, park_timers(saved) ++ actions}

      {:error, _} ->
        case actions do
          [{:reply, from, _}] -> unavailable(from)
          [] -> {:stop, :normal}
        end
    end
  end

  defp park_timers(data) do
    timers = [{{:timeout, :expiry}, :cancel}, {{:timeout, :http}, :cancel}, idle_timer(data) | wake_timer(data)]

    if data.suspend_at && is_nil(data.suspend_ref) do
      delay = max(0, data.suspend_at - System.system_time(:millisecond))
      [{{:timeout, :suspend}, delay, data.suspend_at} | timers]
    else
      timers
    end
  end

  defp detach_owner(from, data) do
    result = if delete(data) == :ok, do: :ok, else: {:error, :unavailable}
    leave(data)
    {:stop_and_reply, :normal, [{:reply, from, result}]}
  end

  defp delete(%{mailbox: nil}), do: :ok
  defp delete(%{principal: p} = data) do
    Mailbox.delete(p.tenant_id, Principal.actor_uid(p),
      server: data.mailbox, fence: {data.journal_id, data.revision})
  catch
    :exit, _ -> {:error, :unavailable}
  end

  defp retire(data) do
    delete(data)
    {:stop, :normal}
  end

  defp wake_timer(%{wake: wake, attach_until: at}) when wake in [:sent, :awake],
    do: [{{:timeout, :wake}, max(0, at - now_ms()), :attach}]

  defp wake_timer(%{wake: :idle, retry_at: at}) when is_integer(at),
    do: [{{:timeout, :wake}, max(0, at - now_ms()), :retry}]

  defp wake_timer(_), do: []

  defp save_parked(data) do
    case persist(data) do
      {:ok, next} -> {:keep_state, next, wake_timer(next)}
      {:error, _} -> {:stop, :normal}
    end
  end

  defp http_timer(%{monitor: nil, http_lease_ms: ms} = data) when is_integer(ms) and ms > 0 do
    now = System.system_time(:millisecond)
    deadline = data.http_deadline || now + ms
    timer = {{:timeout, :http}, max(0, deadline - now), {data.generation, deadline}}
    {%{data | http_deadline: deadline}, [timer]}
  end

  defp http_timer(data), do: {data, []}

  defp new_idle_deadline(data),
    do: System.system_time(:millisecond) + (data.opts[:idle_ttl_ms] || 60_000)

  defp idle_timer(data) do
    deadline = data.idle_deadline || data.parked_until || new_idle_deadline(data)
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

  # The transfer sequence handles exact retries indefinitely. Keep a bounded
  # cross-source fence for divergent snapshots and persist it with the ack.
  defp trim_acks(acked, data) do
    limit = max(1_024, 4 * data.opts[:config].limits.mailbox_max_msgs)
    cutoff = System.system_time(:millisecond) - 3_600_000
    recent = Map.reject(acked, fn {_, at} -> at < cutoff end)

    if map_size(recent) > limit do
      # Evict in batches instead of sorting on every acknowledgement.
      recent |> Enum.sort_by(&elem(&1, 1), :desc) |> Enum.take(div(3 * limit, 4)) |> Map.new()
    else
      recent
    end
  end

  defp dispatch({:detach, principal, epoch}, from, data) do
    cond do
      not current_owner?(data, principal) -> respond(from, {:error, :not_found})
      is_integer(epoch) and epoch < data.session_epoch -> respond(from, {:error, :stale_epoch})
      true -> detach_owner(from, data)
    end
  end

  defp dispatch({:park, principal, args}, from, data) do
    if data.wake == :attached and current_owner?(data, principal),
      do: self_park(data, from, args),
      else: respond(from, {:error, :not_found})
  end

  defp dispatch({:outgoing_hops, principal}, from, data) do
    if current_owner?(data, principal),
      do: respond(from, {:ok, active_hops(data)}),
      else: respond(from, {:error, :not_found})
  end

  defp dispatch({:sent, principal}, from, data) do
    if current_owner?(data, principal) and (data.woke or data.empty_wakes > 0),
      do: commit(from, :ok, %{data | woke: false, empty_wakes: 0, empty_until: nil}),
      else: respond(from, :ok)
  end

  defp dispatch({:replied, principal}, from, data),
    do: dispatch({:replied, principal, nil, true}, from, data)

  defp dispatch({:replied, principal, token, substantive?}, from, data) do
    if current_owner?(data, principal) do
      {next_hops, until} = remaining_inbound_hops(data, token)
      woke = if substantive?, do: false, else: data.woke
      empty = if substantive?, do: 0, else: data.empty_wakes

      if data.woke != woke or data.empty_wakes != empty or data.followup_hops != next_hops or
           data.followup_until != until do
        commit(from, :ok, %{
          data
          | woke: woke,
            empty_wakes: empty,
            empty_until: if(substantive?, do: nil, else: data.empty_until),
            followup_hops: next_hops,
            followup_until: until
        })
      else
        respond(from, :ok)
      end
    else
      respond(from, :ok)
    end
  end

  defp dispatch({:discover}, from, data),
    do: respond(from, {:ok, Map.take(data, [:principal, :topics])})

  defp dispatch({:inbox, limit}, from, data), do: dispatch({:inbox, limit, false}, from, data)

  defp dispatch({:inbox, limit, actor_read}, from, data) do
    messages = for {message, _} <- :queue.to_list(data.inbox), do: message
    batch = if limit == :all, do: messages, else: Enum.take(messages, limit)
    public_batch = Enum.map(batch, &Map.delete(&1, :_reply))
    # Only inbound asks and notifications advance outgoing follow-up depth.
    # Replies to this actor's own asks must not carry hop depth into unrelated asks.
    inbound = Enum.reject(batch, &Map.get(&1, :_reply, false))
    {hops, until} = inbound_hops(data, inbound)

    if actor_read and inbound != [] and {data.followup_hops, data.followup_until} != {hops, until} do
      commit(from, {:ok, public_batch}, %{data | followup_hops: hops, followup_until: until})
    else
      respond(from, {:ok, public_batch})
    end
  end

  # This changes nothing, so the suspend of a parked session stays due.
  defp dispatch({:arrivals, principal}, from, data) do
    count = :queue.len(data.inbox) + length(data.backlog)
    in_grace = data.wake == :awake or (is_integer(data.suspend_at) and is_nil(data.suspend_ref))

    cond do
      not current_owner?(data, principal) -> respond(from, {:error, :not_found})
      data.wake == :attached -> respond(from, {:ok, {:attached, count}})
      in_grace -> respond(from, {:ok, {:parked, count}})
      true -> respond(from, {:error, :not_found})
    end
  end

  defp dispatch({:ack, ids}, from, data) do
    ids = MapSet.new(ids)

    {removed, kept} =
      Enum.split_with(entries(data), fn {msg, _} ->
        MapSet.member?(ids, msg.msg_id)
      end)

    now = System.system_time(:millisecond)
    acked = Enum.reduce(removed, data.acked_ids, fn {msg, _}, acc -> Map.put(acc, msg.msg_id, now) end)
    next = %{data | acked_ids: trim_acks(acked, data)}
    commit(from, {:ok, length(removed)}, refill(next, kept))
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
    route = Map.merge(%{allow_principals: nil, allow_groups: nil, allow_zones: nil}, route)

    with {:ok, %{route_id: id} = route, undo} <- publish(route, data) do
      case persist(put_in(data.routes[id], route)) do
        {:ok, next} ->
          # A second join would leave the group with a member after one leave.
          unless Map.has_key?(data.routes, id),
            do: join(data, [{:route, data.principal.tenant_id, id}])

          respond(from, {:ok, route}, next)

        {:error, _} ->
          undo_publish(undo, data)
          unavailable(from)
      end
    else
      error -> respond(from, error)
    end
  end

  defp dispatch({:unexpose, id}, from, data) do
    with :ok <- sync_route(data, {:revoke, id}) do
      if Map.has_key?(data.routes, id) do
        :pg.leave(scope(data), {:route, data.principal.tenant_id, id}, self())
        commit(from, :ok, %{data | routes: Map.delete(data.routes, id)})
      else
        respond(from, :ok)
      end
    else
      error -> respond(from, error)
    end
  end

  defp dispatch({:route, id, caller}, from, data) do
    with {:ok, route} <- Map.fetch(data.routes, id),
         :ok <- authorize(caller, data.principal, :route, data.opts),
         {:ok, effective} <- effective_route(data, route),
         true <- audience?(caller, effective) do
      respond(from, {:ok, effective})
    else
      _ -> respond(from, {:error, :not_found})
    end
  end

  defp dispatch({:deliver, sender, action, payload, topic, token, expected}, from, data),
    do: dispatch({:deliver, sender, action, payload, topic, token, expected, 0}, from, data)

  defp dispatch({:deliver, sender, action, payload, topic, token, expected, hops}, from, data) do
    with true <- is_nil(expected) or same_activation?(data.principal, expected),
         :ok <- authorize(sender, data.principal, action, data.opts),
         {:ok, next, msg_id} <- enqueue(data, sender, payload, topic, token, hops, id()) do
      commit(from, {:ok, %{msg_id: msg_id}}, next)
    else
      false -> respond(from, {:error, :not_found})
      error -> respond(from, error)
    end
  end

  defp dispatch({:register, sender, id, expiry}, from, data) do
    data = prune(data)

    cond do
      data.wake != :attached or not current_owner?(data, sender) or Map.has_key?(data.used_until, id) or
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
      consume(prune(data), from, claims.ask_id, hash, sender, payload, (claims[:hop_count] || 0) + 1)
    else
      false -> respond(from, {:error, :not_found})
      error -> respond(from, error)
    end
  end

  defp dispatch(_, from, _), do: respond(from, {:error, :not_found})

  defp now_ms, do: System.system_time(:millisecond)
  defp later(a, b), do: Enum.max(Enum.reject([a, b], &is_nil/1), fn -> nil end)

  defp active_hops(data) do
    if is_integer(data[:followup_until]) and data.followup_until > now_ms(),
      do: data[:followup_hops] || 0,
      else: 0
  end

  defp inherited_hops(data, snapshot) do
    if snapshot[:principal] && same_activation?(data.principal, snapshot.principal),
      do: active_hops(snapshot),
      else: 0
  end

  defp remaining_inbound_hops(data, replied_token) do
    inbound =
      for {msg, _} <- entries(data),
          not Map.get(msg, :_reply, false),
          is_nil(replied_token) or msg[:reply_to] != replied_token,
          do: msg

    inbound_hops(data, inbound)
  end

  defp inbound_hops(data, messages) do
    now = now_ms()
    ttl = data.opts[:config].limits.followup_hop_ttl_ms

    for msg <- messages, until = (msg[:received_at] || now) + ttl, until > now, reduce: {0, nil} do
      acc -> max(acc, {(msg[:hop_count] || 0) + 1, until})
    end
  end

  defp publish(%{alias: name} = route, data) when not is_nil(name) do
    ingress = data.opts[:config].wedges.ingress
    named = ingress.named_routes
    p = data.principal

    cond do
      not named.enabled ->
        {:error, :forbidden}

      p.zone not in named.claim_zones and not Policy.tenant_admin?(p, p.tenant_id, data.opts) ->
        {:error, :forbidden}

      not Hostname.valid_alias?(name, Hostname.reserved_aliases(ingress)) ->
        {:error, :invalid_params}

      true ->
        route = Map.put(route, :route_id, name)

        with {:ok, published, previous} <- sync_route(data, {:publish, route}) do
          # The generation fences a late unexpose against a rebind.
          {:ok, Map.put(route, :rebind_generation, published.rebind_generation),
           {published, previous}}
        end
    end
  end

  defp publish(route, data), do: publish_minted(Map.delete(route, :alias), data, @mint_attempts)

  # A word ID can lose a race with another writer. The route table has the
  # final word, so mint again when it refuses the ID.
  defp publish_minted(route, data, attempts) do
    route = Map.put(route, :route_id, mint(data))

    case sync_route(data, {:publish, route}) do
      {:ok, published, _previous} -> {:ok, route, {published, nil}}
      {:error, :route_id_reused} when attempts > 1 -> publish_minted(route, data, attempts - 1)
      error -> error
    end
  end

  defp mint(data) do
    ingress = data.opts[:config].wedges.ingress
    tenant = data.principal.tenant_id
    table = data.opts[:route_table] || :mesh_route_sync

    taken? = fn id ->
      Map.has_key?(data.routes, id) or RouteSync.route_id_taken?(id, route_table: table) or
        :pg.get_members(scope(data), {:route, tenant, id}) != []
    end

    Hostname.mint_route_id(ingress.route_id_format,
      shard: data.opts[:shard] || "a",
      taken?: taken?,
      reserved_aliases: Hostname.reserved_aliases(ingress)
    )
  end

  # An admin can narrow the audience or move an alias while this session still
  # remembers its claim. Check ownership, generation and audience against the
  # live grant so narrowed permissions take effect immediately.
  defp effective_route(_data, %{alias: nil} = route), do: {:ok, route}

  defp effective_route(data, %{alias: _} = route) do
    with %{rebind_generation: generation} = live <- live_alias(data, route.route_id),
         true <- generation == Map.get(route, :rebind_generation, generation) do
      {:ok,
       Map.merge(
         route,
         Map.take(live, [:allow_principals, :allow_groups, :allow_zones, :route_epoch])
       )}
    else
      _ -> :error
    end
  end

  defp effective_route(_data, route), do: {:ok, route}

  # The live grant of an alias, if this actor has it.
  defp live_alias(data, id) do
    uid = Principal.actor_uid(data.principal)

    case RouteSync.lookup_route(id, route_opts(data)) do
      {:ok, %{route_kind: :named, owner_actor_uid: ^uid} = route} -> route
      _ -> nil
    end
  end

  defp route_opts(data) do
    [
      tenant_id: data.principal.tenant_id,
      route_sync: data.opts[:route_sync] || RouteSync,
      route_table: data.opts[:route_table] || :mesh_route_sync
    ]
  end

  # The caller got an error, so the new audience must not stay live. The fences
  # keep a rebind by an admin out of this. A revocation retires an alias, so an
  # update first tries to bring the previous grant back.
  defp undo_publish({nil, _}, _), do: :ok

  defp undo_publish({published, previous}, data) do
    opts = route_opts(data)
    generation = published.rebind_generation

    restored =
      with %{rebind_generation: ^generation} <- previous,
           grant = %{previous | route_epoch: published.route_epoch + 1},
           expected = [expected_rebind_generation: generation],
           {:ok, _} <- RouteSync.put_named_route(grant, expected ++ opts) do
        :ok
      else
        _ -> :revoke
      end

    case restored do
      :ok -> :ok
      :revoke -> revoke_published(published, opts, 2)
    end
  catch
    :exit, _ -> revoke_published(published, route_opts(data), 1)
  end

  defp revoke_published(published, opts, attempts) do
    result =
      try do
        RouteSync.revoke_route(published.tenant_id, published.route_id, fences(published) ++ opts)
      catch
        :exit, _ -> {:error, :unavailable}
      end

    case result do
      {:ok, _} ->
        :ok

      {:error, reason} when reason in [:not_found, :revoked, :stale_route_epoch] ->
        :ok

      _ when attempts > 1 ->
        revoke_published(published, opts, attempts - 1)

      error ->
        :telemetry.execute([:mesh, :session, :expose_rollback_failed], %{count: 1}, %{
          tenant_id: published.tenant_id,
          route_id: published.route_id,
          reason: error
        })

        error
    end
  end

  defp fences(route) do
    [
      expected_owner_uid: route.owner_actor_uid,
      expected_rebind_generation: route.rebind_generation,
      route_kind: route.route_kind
    ]
  end

  defp sync_route(data, operation) do
    opts = data.opts
    server = opts[:route_sync] || RouteSync
    config = opts[:config]

    configured =
      config.wedges.ingress.enabled or not is_nil(opts[:route_sync]) or
        config.adapters.route_store.backend != :runtime_derived or
        config.extensions.acp.enabled or config.extensions.room.enabled

    pid = GenServer.whereis(server)
    local_only = not configured and is_nil(pid)
    unbound_allowed = local_only and opts[:allow_unbound_local_routes] == true

    cond do
      match?({:publish, _}, operation) and not unbound_allowed and not bound?(data.principal) ->
        {:error, :unauthorized}

      local_only ->
        local_route(data, operation)

      is_nil(pid) ->
        {:error, :unavailable}

      true ->
        sync_route(data, operation, pid)
    end
  rescue
    ArgumentError -> {:error, :unavailable}
  catch
    :exit, _ -> {:error, :unavailable}
  end

  defp local_route(data, {:revoke, id}) do
    if Map.has_key?(data.routes, id), do: :ok, else: {:error, :not_found}
  end

  # Only the route table can tell that an alias has one owner.
  defp local_route(_, {:publish, %{alias: _}}), do: {:error, :unavailable}
  defp local_route(_, {:publish, _}), do: {:ok, nil, nil}

  defp bound?(%{runtime_binding: %{actor_uid: uid, activation_id: activation}}),
    do: Enum.all?([uid, activation], &(is_binary(&1) and String.trim(&1) != ""))

  defp bound?(_), do: false

  defp sync_route(data, {:publish, route}, server) do
    p = data.principal

    # The endpoint is a runtime selector, never a caller-supplied upstream URL.
    grant = %{
      route_id: route.route_id,
      tenant_id: p.tenant_id,
      shard: data.opts[:shard] || "a",
      owner_actor_id: p.actor_id,
      owner_actor_uid: p.runtime_binding.actor_uid,
      activation_id: p.runtime_binding.activation_id,
      owner_zone: p.zone,
      endpoint_name: route.endpoint,
      allow_principals: route.allow_principals,
      allow_groups: route.allow_groups,
      allow_zones: route.allow_zones
    }

    if route[:alias] do
      RouteSync.put_named_route(grant, return_previous: true, route_sync: server)
    else
      with {:ok, published} <- RouteSync.put_route(grant, route_sync: server),
           do: {:ok, published, nil}
    end
  end

  defp sync_route(data, {:revoke, id}, server) do
    p = data.principal
    tenant = p.tenant_id
    uid = Principal.actor_uid(p)
    opts = Keyword.put(route_opts(data), :route_sync, server)
    claim = data.routes[id]

    # The grant outlives the process that published it. A reattached actor may
    # have no local route entry and a different activation.
    with true <- bound?(p),
         ^server <- :ets.info(opts[:route_table], :owner),
         {:ok, %{tenant_id: ^tenant, owner_actor_uid: ^uid} = route} <-
           RouteSync.lookup_route(id, opts) do
      # A rebind can win the race with this call. Name the binding to retire.
      generation = Map.get(claim || %{}, :rebind_generation, route.rebind_generation)
      expected = fences(%{route | rebind_generation: generation})
      commit_revocation(tenant, id, expected ++ opts)
    else
      :undefined -> {:error, :unavailable}
      other when is_pid(other) -> {:error, :unavailable}
      {:error, :revoked} ->
        with :ok <- local_route(data, {:revoke, id}) do
          expected =
            if claim[:alias],
              do: [
                expected_owner_uid: uid,
                expected_rebind_generation: Map.get(claim, :rebind_generation, 0),
                route_kind: :named
              ],
              else: []

          commit_revocation(tenant, id, expected ++ opts)
        end

      {:error, :unavailable} = error -> error
      _ -> {:error, :not_found}
    end
  end

  defp commit_revocation(tenant, id, opts) do
    with {:ok, _} <- RouteSync.revoke_route(tenant, id, opts),
         {:error, :revoked} <- RouteSync.lookup_route(id, opts) do
      :ok
    else
      {:error, reason} = error when reason in [:not_found, :stale_route_epoch] -> error
      _ -> {:error, :unavailable}
    end
  end

  defp consume(data, from, id, hash, sender, payload, hops) do
    case {Map.has_key?(data.pending, id), Map.get(data.consumed, id)} do
      {true, nil} ->
        case enqueue(data, sender, payload, nil, nil, hops, id, true) do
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

                {:keep_state, saved, [{:reply, from, {:ok, :accepted}} | cancel_grace(saved, [])]}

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

  defp enqueue(data, sender, payload, topic, token, hops, msg_id, reply? \\ false) do
    limits = data.opts[:config].limits
    payload_bytes = payload_size(payload)
    size = payload_bytes + if(topic, do: payload_size(topic), else: 0)

    if hops > limits.max_message_hops or data.backlog != [] or payload_bytes > limits.max_payload_bytes or
         :queue.len(data.inbox) >= limits.mailbox_max_msgs or
         data.bytes + size > limits.mailbox_max_bytes do
      {:error, :overloaded}
    else
      {_, identity} = Policy.sender_identity(sender, data.principal, Keyword.put(data.opts, :parked_recipient, data.wake != :attached))

      message = %{
        tenant_id: sender.tenant_id,
        msg_id: msg_id,
        from: identity,
        from_zone: sender.zone,
        hop_count: hops,
        topic: topic,
        reply_to: token,
        payload: payload,
        received_at: System.system_time(:millisecond)
      }

      message = if reply?, do: Map.put(message, :_reply, true), else: message

      next = %{data | inbox: :queue.in({message, size}, data.inbox), bytes: data.bytes + size}
      with {:ok, next} <- maybe_wake(next), do: {:ok, next, msg_id}
    end
  end

  defp wake_key(%{runtime_binding: nil}), do: nil

  defp wake_key(%{runtime_binding: binding} = principal),
    do: {principal.tenant_id, binding.actor_uid, binding.activation_id}

  defp await_grace_attach(data, deadline) do
    until = deadline || now_ms() + data.opts[:config].limits.wake_attach_timeout_ms
    %{data | suspend_at: nil, wake: :awake, attach_until: until, wake_target: nil, retry_at: nil}
  end

  # An arrival before suspend leaves the resident harness running. Invalidate
  # the timer by deadline, including a timeout already in the event queue.
  defp maybe_wake(%{suspend_at: at, suspend_ref: nil} = data) when is_integer(at),
    do: {:ok, await_grace_attach(data, nil)}

  defp maybe_wake(%{wake: :idle, principal: %{runtime_binding: binding} = p} = data)
       when not is_nil(binding) do
    key = wake_key(p)
    now = now_ms()
    limits = data.opts[:config].limits

    cond do
      is_integer(data.empty_until) and data.empty_until > now ->
        {:error, :overloaded}

      # An idle session retains the target only while retrying a reserved wake.
      # Additional deliveries join that attempt without shortening its backoff.
      data.wake_target == key and is_integer(data.retry_at) and data.retry_at > now ->
        {:ok, data}

      data.wake_target == key ->
        {:ok, %{data | wake: :pending, retry_at: nil}}

      data.wake_failures >= limits.wake_failure_budget and is_integer(data.retry_at) and
          data.retry_at > now ->
        {:error, :overloaded}

      true ->
        with {:ok, history} <- Runtime.Wakes.reserve(data.opts, key, p.zone, data.wake_history) do
          # Permit one probe. Another empty park opens the breaker again.
          empty = if data.empty_until, do: limits.wake_failure_budget - 1, else: data.empty_wakes

          failures =
            if data.wake_failures >= limits.wake_failure_budget, do: 0, else: data.wake_failures

          {:ok,
           %{
             data
             | wake: :pending,
               wake_history: history,
               wake_target: key,
               empty_until: nil,
               empty_wakes: empty,
               wake_failures: failures,
               retry_at: nil
           }}
        end
    end
  end

  defp maybe_wake(data), do: {:ok, data}

  # Start I/O only after committing the inbox and the wake reservation. If
  # Suspend is in flight, its DOWN event starts the wake after it completes.
  defp start_reserved_wake(%{wake: :pending, wake_ref: nil, suspend_ref: nil, wake_target: key} = data)
       when not is_nil(key) do
    ref = Runtime.Wakes.request_reserved(data.opts, key, data.generation)
    %{data | wake_ref: ref}
  end

  defp start_reserved_wake(data), do: data

  defp wake_result({:ok, response}, %{wake_target: {tenant, uid, activation} = key} = data) do
    with ^key <- wake_key(data.principal),
         {:ok, %{runtime_binding: binding}} <-
           Mesh.Adapter.GRPC.validate_wake(response, uid, activation),
         ^tenant <- Map.get(response, :tenant_id, tenant),
         ^tenant <- Map.get(binding, :tenant_id, tenant),
         true <- valid_transition?(data, binding, response) do
      until = now_ms() + data.opts[:config].limits.wake_attach_timeout_ms
      save_parked(%{data | wake: :sent, wake_ref: nil, wake_failures: 0, retry_at: nil, attach_until: until})
    else
      _ -> wake_result({:error, :invalid_wake_response}, data)
    end
  end

  defp wake_result({:resolved, {:ok, endpoint}}, %{wake_target: {tenant, uid, activation}} = data) do
    with {:ok, %{runtime_binding: binding}} <-
           Mesh.Adapter.GRPC.validate_wake(endpoint, uid, activation),
         ^tenant <- Map.get(endpoint, :tenant_id, tenant),
         ^tenant <- Map.get(binding, :tenant_id, tenant) do
      binding = Map.take(binding, [:actor_uid, :activation_id, :runtime_ref])
      next = put_in(data.principal.runtime_binding, binding)

      if binding.activation_id == activation do
        # The same run can still be waking. Back off before asking again.
        wake_failed(next)
      else
        next = %{
          next
          | followup_hops: 0,
            followup_until: nil,
            wake: :idle,
            wake_ref: nil,
            wake_target: nil
        }

        case maybe_wake(next) do
          {:ok, reserved} -> save_parked(reserved)
          _ -> wake_failed(next)
        end
      end
    else
      _ -> wake_failed(data)
    end
  end

  defp wake_result({:resolved, {:error, :not_found}}, data) do
    if is_integer(data.suspended_at) and
         now_ms() - data.suspended_at < data.opts[:config].limits.wake_suspend_grace_ms,
       do: wake_failed(data),
       else: retire(data)
  end

  defp wake_result({:resolved, {:error, reason}}, data), do: wake_result({:error, reason}, data)

  defp wake_result({:error, reason}, data)
       when reason in [:unavailable, :timeout, :circuit_open, :overloaded],
       do: wake_failed(data, data.wake_target)

  defp wake_result(_, data), do: wake_failed(data)

  defp wake_failed(data, reservation \\ nil) do
    failures = data.wake_failures + 1
    limits = data.opts[:config].limits

    delay =
      if is_nil(reservation) and failures >= limits.wake_failure_budget do
        limits.wake_failure_cooldown_ms
      else
        min(
          limits.wake_retry_max_ms,
          limits.wake_retry_base_ms * Integer.pow(2, min(failures - 1, 30))
        )
      end

    save_parked(%{
      data
      | wake: :idle,
        wake_ref: nil,
        wake_target: reservation,
        wake_failures: failures,
        retry_at: now_ms() + delay,
        attach_until: nil
    })
  end

  defp valid_transition?(data, binding, response) do
    current = data.principal.runtime_binding

    if binding.activation_id == current.activation_id do
      ref = Map.get(current, :runtime_ref)
      Map.get(binding, :runtime_ref, ref) == ref
    else
      # GRPC independently resolves a restore. In-process adapters must
      # explicitly identify the run from which they restored the actor.
      Map.get(response, :resumed_from) == current.activation_id or
        match?({Mesh.Adapter.GRPC, _}, Runtime.adapter(data.opts))
    end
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
    zones = route[:allow_zones]

    (is_nil(principals) and is_nil(groups) and is_nil(zones)) or
      caller.actor_id in (principals || []) or caller.zone in (zones || []) or
      Enum.any?(caller.groups, &(&1 in (groups || [])))
  end

  defp current_owner?(%{principal: owner}, principal),
    do: same_activation?(owner, principal) and not Principal.expired?(principal)

  # An ask fences the recipient activation, not the recipient's old JWT.
  defp same_activation?(owner, principal) do
    same_owner?(owner, principal) and owner.zone == principal.zone and
      Principal.activation_id(owner) == Principal.activation_id(principal)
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
