defmodule Mesh.ParkedLoader do
  @moduledoc "Recover a page at a time after boot, a lost owner or a missed cluster event."
  use GenServer
  alias Mesh.{Principal, SessionSup}
  alias Mesh.Store.Mailbox

  def start_link(opts), do: GenServer.start_link(__MODULE__, opts)

  @impl true
  def init(opts) do
    # Safe term decoding needs the snapshot atoms on a cold VM.
    for module <- [Mesh.Session, Mesh.Topic, Principal, DateTime, Calendar.ISO],
        do: Code.ensure_loaded!(module)

    pg = opts[:pg] || :mesh_pg
    :ok = :pg.join(pg, __MODULE__, self())
    :pg.monitor(pg, __MODULE__)
    {:ok, schedule(%{opts: opts, pg: pg, cursor: nil, timer: nil}, 0)}
  end

  @impl true
  def handle_info({_, :leave, __MODULE__, _}, state) do
    if state.timer, do: Process.cancel_timer(state.timer)
    {:noreply, schedule(%{state | cursor: nil}, 100)}
  end

  def handle_info({:timeout, ref, :scan}, %{opts: opts, timer: ref} = state) do
    with pid when is_pid(pid) <- GenServer.whereis(opts[:mailbox_store] || Mailbox),
         pid when is_pid(pid) <- GenServer.whereis(opts[:wakes] || Mesh.Runtime.Wakes),
         {:ok, rows, cursor} <- Mailbox.parked_page(state.cursor, opts) do
      for {key, deadline} <- rows, do: recover(key, deadline, state)
      {:noreply, schedule(%{state | cursor: cursor}, if(cursor, do: 10, else: 5_000))}
    else
      _ -> {:noreply, schedule(state, 250)}
    end
  catch
    :exit, _ -> {:noreply, schedule(state, 1_000)}
  end

  def handle_info(_, state), do: {:noreply, state}

  defp schedule(state, delay), do: %{state | timer: :erlang.start_timer(delay, self(), :scan)}

  defp recover({tenant, uid}, deadline, %{opts: opts, pg: pg}) do
    now = System.system_time(:millisecond)

    with true <- deadline <= now or :pg.get_members(pg, {:actor_uid, tenant, uid}) == [],
         {:ok, %{state: :parked, principal: p, parked_until: ^deadline} = row} <-
           Mailbox.load(tenant, uid, opts),
         true <- p.tenant_id == tenant and Principal.actor_uid(p) == uid do
      if deadline <= now do
        Mailbox.delete(tenant, uid, [fence: {row.journal_id, row.revision}] ++ opts)
      else
        SessionSup.hydrate(row, opts)
      end
    end
  end
end
