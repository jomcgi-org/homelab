defmodule Mesh.SessionSup do
  @moduledoc "Serializes local admission. Discovery spans the connected nodes in the pg scope."
  use DynamicSupervisor
  alias Mesh.{Cluster, Principal, Session}

  def start_link(opts) do
    DynamicSupervisor.start_link(__MODULE__, opts, name: opts[:sessions] || __MODULE__)
  end

  @impl true
  def init(opts) do
    DynamicSupervisor.init(
      strategy: :one_for_one,
      max_children: opts[:config].limits.max_sessions,
      extra_arguments: [opts]
    )
  end

  def attach(principal, opts \\ []) do
    epoch = if is_nil(opts[:session_epoch]), do: 0, else: opts[:session_epoch]

    lease = opts[:http_lease_ms] || opts[:http_attachment_lease_ms]
    stream = opts[:stream] || opts[:stream_pid]

    cond do
      not is_nil(lease) and not (is_integer(lease) and lease > 0) ->
        {:error, :invalid_params}

      not is_integer(epoch) or epoch < 0 ->
        {:error, :invalid_params}

      Principal.expired?(principal) ->
        {:error, :not_found}

      true ->
        start_local(principal, opts, {principal, stream, epoch, nil, lease}, fn pid ->
          Session.reattach(pid, principal, stream, epoch, lease)
        end)
    end
  end

  @doc false
  def hydrate(%{state: :parked, principal: principal, session_epoch: epoch} = row, opts) do
    args = {principal, nil, epoch, Map.put(row, :hydrate, true), nil}
    start_local(principal, opts, args, fn _ -> :already_present end)
  end

  @spec local_sessions(keyword()) :: [pid()]
  def local_sessions(opts \\ []) do
    for {_, pid, _, _} <- DynamicSupervisor.which_children(opts[:sessions] || __MODULE__),
        is_pid(pid),
        Process.alive?(pid),
        do: pid
  end

  def adopt_handoff(target, snapshot, opts) do
    remote_opts = opts[:remote_opts] || Keyword.take(opts, [:pg, :sessions, :cluster])
    timeout = opts[:timeout_ms] || 5_000
    :erpc.call(target, __MODULE__, :adopt_local_handoff, [snapshot, remote_opts], timeout)
  catch
    :error, {:erpc, reason} -> {:error, reason}
    :error, {:exception, reason, _} -> {:error, reason}
    :exit, _ -> {:error, :unavailable}
  end

  @doc false
  def adopt_local_handoff(%{principal: principal, session_epoch: epoch} = snapshot, opts) do
    start_local(principal, opts, {principal, nil, epoch, snapshot, snapshot[:http_lease_ms]}, fn pid ->
      Session.adopt(pid, snapshot)
    end)
  end

  # Always admit on this node. Reattaching a remote pid would bypass election
  # and leave ownership on a node that may already be draining.
  defp start_local(principal, opts, args, existing) do
    scope = opts[:pg] || :mesh_pg
    actor = {:actor, principal.tenant_id, principal.actor_id}

    cond do
      Cluster.draining?(opts[:cluster] || Cluster) ->
        {:error, :unavailable}

      pid = List.first(:pg.get_local_members(scope, actor)) ->
        existing.(pid)

      identity_conflict?(scope, actor, principal) ->
        {:error, :not_found}

      true ->
        case DynamicSupervisor.start_child(opts[:sessions] || __MODULE__, {Session, args}) do
          {:error, :max_children} -> {:error, :overloaded}
          {:error, {:already_started, pid}} -> existing.(pid)
          result -> result
        end
    end
  end

  # Neither an actor name nor a durable UID may be rebound to a different
  # owner merely because the original attachment lives on another node.
  defp identity_conflict?(scope, actor, principal) do
    uid = {:actor_uid, principal.tenant_id, Principal.actor_uid(principal)}
    actors = :pg.get_members(scope, actor)
    uids = :pg.get_members(scope, uid)

    Enum.any?((actors -- uids) ++ (uids -- actors), fn pid ->
      case Session.info(pid) do
        {:ok, %{principal: other, state: state}} when state in [:attached, :parked] ->
          other.actor_id != principal.actor_id or
            Principal.actor_uid(other) != Principal.actor_uid(principal)

        _ ->
          false
      end
    end)
  end

  def lookup(group, opts) do
    candidates =
      for pid <- :pg.get_members(opts[:pg] || :mesh_pg, group),
          {:ok, %{state: state} = info} <- [Session.info(pid)],
          state in [:attached, :parked],
          do: {Session.rank(info, pid), pid}

    case Enum.max(candidates, fn -> nil end) do
      nil -> {:error, :not_found}
      {_, pid} -> {:ok, pid}
    end
  end

  def owner(%Principal{} = principal, opts) do
    if Principal.expired?(principal) do
      {:error, :not_found}
    else
      with {:ok, pid} <- lookup({:actor, principal.tenant_id, principal.actor_id}, opts) do
        Session.owner(pid, principal, opts)
      end
    end
  end
end
