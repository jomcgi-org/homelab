defmodule Mesh.StoreGate do
  @moduledoc """
  Passes each call to the route store, but holds the grants that `:hold` selects
  until the test releases them. Two replicas then write from the same knowledge.
  """
  use GenServer
  import ExUnit.Assertions

  def start_link(opts), do: GenServer.start_link(__MODULE__, Map.new(opts))

  @doc "Waits until `count` gates hold a grant, and returns the gates."
  def held(count) do
    gates =
      for _ <- 1..count do
        assert_receive {:held, gate, _}, 2_000
        gate
      end

    assert length(Enum.uniq(gates)) == count
    gates
  end

  def release(gates), do: Enum.each(gates, &send(&1, :release))

  @impl true
  def init(state), do: {:ok, state}

  @impl true
  def handle_call({:put, route} = op, _, state), do: pass(op, hold(route, state))

  def handle_call({:put_word_if_absent, route, _} = op, _, state),
    do: pass(op, hold(route, state))

  def handle_call(op, _, state), do: pass(op, state)

  defp pass(op, state), do: {:reply, GenServer.call(state.store, op, :infinity), state}

  defp hold(route, state) do
    if state.hold.(route) do
      send(state.observer, {:held, self(), route})

      receive do
        :release -> %{state | hold: fn _ -> false end}
      after
        4_000 -> state
      end
    else
      state
    end
  end
end
