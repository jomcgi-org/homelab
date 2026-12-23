defmodule Mesh.SessionSup do
  @moduledoc "Single-node ownership and atomic admission through DynamicSupervisor."
  use DynamicSupervisor
  alias Mesh.{Principal, Session}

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
    case lookup({:actor, principal.tenant_id, principal.actor_id}, opts) do
      {:ok, pid} ->
        Session.reattach(pid, principal, opts[:stream])

      {:error, :not_found} ->
        child = {Session, {principal, opts[:stream]}}

        case DynamicSupervisor.start_child(opts[:sessions] || __MODULE__, child) do
          {:error, :max_children} -> {:error, :overloaded}
          {:error, {:already_started, pid}} -> Session.reattach(pid, principal, opts[:stream])
          result -> result
        end
    end
  end

  def lookup(group, opts) do
    case :pg.get_local_members(opts[:pg] || :mesh_pg, group) do
      [pid] -> {:ok, pid}
      _ -> {:error, :not_found}
    end
  end

  def owner(%Principal{} = principal, opts) do
    with {:ok, pid} <- lookup({:actor, principal.tenant_id, principal.actor_id}, opts),
         {:ok, %{principal: ^principal, state: :attached}} <- Session.info(pid) do
      {:ok, pid}
    else
      _ -> {:error, :not_found}
    end
  end
end
