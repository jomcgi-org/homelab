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

  @spec join_peer(node(), keyword()) ::
          :ok | {:error, :region_mismatch | :unreachable | :insecure_distribution}
  def join_peer(peer, opts \\ []) do
    server = opts[:cluster_server] || opts[:cluster] || __MODULE__
    timeout = opts[:timeout_ms] || 1_000

    with :ok <- GenServer.call(server, :verify_distribution),
         region = data_region(server),
         true <- Node.connect(peer),
         info = :erpc.call(peer, __MODULE__, :node_info, [remote_server(opts)], timeout),
         {:ok, _} <- check_peer(peer, info, region) do
      :ok
    else
      {:error, :region_mismatch} = error -> error
      {:error, _} = error -> reject(peer, error)
      _ -> reject(peer, {:error, :unreachable})
    end
  catch
    _, _ -> reject(peer, {:error, :unreachable})
  end

  defp reject(peer, error) do
    Node.disconnect(peer)
    error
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

  defp check_peer(peer, %{data_region: other}, region) when other != region,
    do: reject(peer, {:error, :region_mismatch})

  defp check_peer(peer, _, _), do: reject(peer, {:error, :unreachable})

  @doc "Spread retries uniformly within ±20% by default, with an optional hard cap."
  @spec reconnect_jitter_ms(pos_integer(), keyword()) :: pos_integer()
  def reconnect_jitter_ms(base_ms, opts \\ []) when is_integer(base_ms) and base_ms > 0 do
    spread = div(base_ms * max(0, Keyword.get(opts, :jitter_pct, 20)), 100)
    high = max(1, min(opts[:max_ms] || base_ms + spread, base_ms + spread))
    low = min(high, max(1, base_ms - spread))
    low + :rand.uniform(high - low + 1) - 1
  end

  @impl true
  def init(opts) do
    cluster = if opts[:config], do: opts[:config].cluster, else: %{}
    region = opts[:data_region] || cluster[:data_region] || "local"
    strict = opts[:allow_insecure_dist] != true and cluster[:require_tls] != false
    state = %{data_region: region, draining: false, strict: strict}

    case verify_distribution(state) do
      :ok -> {:ok, state}
      {:error, reason} -> {:stop, reason}
    end
  end

  defp verify_distribution(%{strict: false}), do: :ok

  defp verify_distribution(state) do
    if Node.alive?() do
      with {:ok, [[~c"inet_tls"]]} <- :init.get_argument(:proto_dist),
           # Inspect the options loaded by OTP, not a replaceable file.
           :error <- :init.get_argument(:ssl_dist_opt),
           [{:server, server}] <- :ets.lookup(:ssl_dist_opts, :server),
           [{:client, client}] <- :ets.lookup(:ssl_dist_opts, :client),
           true <- server[:fail_if_no_peer_cert] == true,
           {:ok, domain} <- identity(server, state.data_region),
           {:ok, ^domain} <- identity(client, state.data_region) do
        :ok
      else
        _ -> {:error, :insecure_distribution}
      end
    else
      :ok
    end
  rescue
    _ -> {:error, :insecure_distribution}
  catch
    _, _ -> {:error, :insecure_distribution}
  end

  defp identity(options, region) do
    alias Mesh.Cluster.Spiffe
    prefix = "/region/#{region}/"

    with :verify_peer <- options[:verify],
         {verify, %{allowed_prefix: ^prefix, trust_domain: domain} = state} <- options[:verify_fun],
         true <- verify == (&Spiffe.verify_peer/3),
         {:ok, pem} <- File.read(options[:certfile]),
         [{:Certificate, der, _} | _] <- :public_key.pem_decode(pem),
         cert = :public_key.pkix_decode_cert(der, :otp),
         {:valid, _} <- verify.(cert, :valid_peer, %{state | allowed_ids: nil}) do
      {:ok, domain}
    else
      _ -> :error
    end
  end

  @impl true
  def handle_call(:verify_distribution, _from, state),
    do: {:reply, verify_distribution(state), state}

  def handle_call(:node_info, _from, state) do
    info = state |> Map.take([:data_region, :draining]) |> Map.put(:node, node())
    {:reply, info, state}
  end

  def handle_call({:draining, draining}, _from, state),
    do: {:reply, :ok, %{state | draining: draining}}
end
