defmodule Mesh.Meter.Channel do
  @moduledoc """
  Owns the gRPC channel that all workers of one broker share. It connects in
  the background and tells the broker each change. Without a channel, an RPC
  opens a connection of its own.
  """
  use GenServer

  @retry_ms 5_000

  def start_link(owner, rpc), do: GenServer.start_link(__MODULE__, {owner, rpc})

  @impl true
  def init({owner, rpc}) do
    # terminate/2 must run, because the gRPC application supervises the channel.
    Process.flag(:trap_exit, true)
    {:ok, %{owner: owner, rpc: rpc, channel: nil, monitor: nil}, {:continue, :connect}}
  end

  @impl true
  def handle_continue(:connect, state), do: {:noreply, connect(state)}

  @impl true
  def handle_info(:connect, state), do: {:noreply, connect(state)}

  def handle_info({:DOWN, ref, :process, _, _}, %{monitor: ref} = state) do
    send(state.owner, {:channel, self(), nil})
    disconnect(state.channel)
    {:noreply, connect(%{state | channel: nil, monitor: nil})}
  end

  def handle_info(_, state), do: {:noreply, state}

  @impl true
  def terminate(_, state), do: disconnect(state.channel)

  defp connect(state) do
    case Mesh.Meter.GRPC.connect(state.rpc) do
      {:ok, channel} ->
        send(state.owner, {:channel, self(), channel})
        %{state | channel: channel, monitor: monitor(channel)}

      _ ->
        Process.send_after(self(), :connect, @retry_ms)
        state
    end
  end

  defp monitor(%{adapter_payload: %{conn_pid: pid}}) when is_pid(pid), do: Process.monitor(pid)
  defp monitor(_), do: nil

  defp disconnect(nil), do: :ok

  defp disconnect(channel) do
    GRPC.Stub.disconnect(channel)
    :ok
  catch
    :exit, _ -> :ok
  end
end
