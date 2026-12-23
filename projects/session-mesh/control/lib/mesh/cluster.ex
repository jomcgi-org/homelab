defmodule Mesh.Cluster do
  @moduledoc """
  Node membership within one data region. Distribution TLS enforces the region
  before BEAM connects. The membership check also rejects misconfigured peers.
  """
  use GenServer

  @type info :: %{node: node(), data_region: String.t(), draining: boolean()}

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  @spec data_region(GenServer.server()) :: String.t()
  def data_region(server \\ __MODULE__), do: node_info(server).data_region

  @spec draining?(GenServer.server()) :: boolean()
  def draining?(server \\ __MODULE__), do: node_info(server).draining

  @spec set_draining(boolean(), GenServer.server()) :: :ok
  def set_draining(draining, server \\ __MODULE__) when is_boolean(draining),
    do: GenServer.call(server, {:draining, draining})

  @spec node_info(GenServer.server()) :: info()
  def node_info(server \\ __MODULE__), do: GenServer.call(server, :node_info)

  @spec join_peer(node(), keyword()) :: :ok | {:error, :region_mismatch | :unreachable}
  def join_peer(peer, opts \\ []) do
    region = data_region(opts[:cluster_server] || opts[:cluster] || __MODULE__)

    if Node.connect(peer) == true do
      info = :erpc.call(peer, __MODULE__, :node_info, [remote_server(opts)])

      case check_peer(peer, info, region) do
        {:ok, _} -> :ok
        error -> error
      end
    else
      {:error, :unreachable}
    end
  catch
    :error, {:erpc, _} -> {:error, :unreachable}
    :error, {:exception, _, _} -> {:error, :unreachable}
    :exit, _ -> {:error, :unreachable}
  end

  @spec peers(keyword()) :: [node()]
  def peers(opts \\ []) do
    region = data_region(opts[:cluster_server] || opts[:cluster] || __MODULE__)
    nodes = Node.list()
    # Bound discovery by one timeout, even when several peers are unavailable.
    replies =
      :erpc.multicall(
        nodes,
        __MODULE__,
        :node_info,
        [remote_server(opts)],
        opts[:timeout_ms] || 1_000
      )

    for {peer, {:ok, info}} <- Enum.zip(nodes, replies),
        check_peer(peer, info, region) == {:ok, false},
        do: peer
  end

  defp remote_server(opts),
    do: opts[:remote_server] || opts[:remote_opts][:cluster] || opts[:cluster] || __MODULE__

  defp check_peer(peer, %{node: peer, data_region: region, draining: draining}, region)
       when is_boolean(draining),
       do: {:ok, draining}

  defp check_peer(peer, %{data_region: other}, region) when other != region do
    Node.disconnect(peer)
    {:error, :region_mismatch}
  end

  defp check_peer(_, _, _), do: {:error, :unreachable}

  @doc "Spread retries uniformly within ±20% by default, with an optional hard cap."
  @spec reconnect_jitter_ms(pos_integer(), keyword()) :: pos_integer()
  def reconnect_jitter_ms(base_ms, opts \\ []) when is_integer(base_ms) and base_ms > 0 do
    spread = div(base_ms * max(0, Keyword.get(opts, :jitter_pct, 20)), 100)
    high = max(1, min(opts[:max_ms] || base_ms + spread, base_ms + spread))
    low = min(high, max(1, base_ms - spread))
    low + :rand.uniform(high - low + 1) - 1
  end

  @impl true
  def init(opts),
    do: {:ok, %{data_region: Keyword.get(opts, :data_region, "local"), draining: false}}

  @impl true
  def handle_call(:node_info, _from, state), do: {:reply, Map.put(state, :node, node()), state}

  def handle_call({:draining, draining}, _from, state),
    do: {:reply, :ok, %{state | draining: draining}}
end
