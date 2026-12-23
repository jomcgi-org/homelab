defmodule Mesh.PolicyStore do
  @moduledoc """
  Owns the last valid policy independently of the reloader.
  Readers fetch a complete snapshot with one protected ETS lookup.
  """
  use GenServer

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  @spec get_snapshot(:ets.table() | GenServer.server()) :: {:ok, map()} | :empty
  def get_snapshot(table_or_server \\ :mesh_policy_store)

  def get_snapshot(table) when is_atom(table) or is_reference(table) do
    case :ets.lookup(table, :snapshot) do
      [{:snapshot, snapshot}] -> {:ok, snapshot}
      [] -> :empty
    end
  rescue
    ArgumentError ->
      case is_atom(table) && Process.whereis(table) do
        pid when is_pid(pid) -> get_snapshot(pid)
        _ -> :empty
      end
  end

  def get_snapshot(server) do
    GenServer.call(server, :snapshot)
  catch
    :exit, {:noproc, _} -> :empty
  end

  @spec put_snapshot(GenServer.server(), map()) :: :ok
  def put_snapshot(server \\ __MODULE__, snapshot), do: GenServer.call(server, {:put, snapshot})
  @spec clear(GenServer.server()) :: :ok
  def clear(server \\ __MODULE__), do: GenServer.call(server, :clear)

  @impl true
  def init(opts) do
    table =
      :ets.new(Keyword.get(opts, :table, :mesh_policy_store), [
        :named_table,
        :set,
        :protected,
        {:heir, self(), :policy_store},
        read_concurrency: true
      ])

    {:ok, table}
  end

  @impl true
  def handle_call(:snapshot, _from, table), do: {:reply, get_snapshot(table), table}

  def handle_call({:put, snapshot}, _from, table) do
    true = :ets.insert(table, {:snapshot, snapshot})
    {:reply, :ok, table}
  end

  def handle_call(:clear, _from, table) do
    true = :ets.delete(table, :snapshot)
    {:reply, :ok, table}
  end
end
