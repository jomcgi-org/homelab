defmodule Mesh.Meter.GRPC do
  @moduledoc """
  MeterService bridge. Brokers own a reusable Mint channel for their lifetime.
  Configure :tls_ca_file for peer verification, and :tls_cert_file with
  :tls_key_file for mutual TLS. Each option also accepts MESH_METER_TLS_*
  or MESH_ADAPTER_TLS_* environment settings ending in CA_FILE, CERT_FILE
  or KEY_FILE. Supply the service bearer separately from the charge token.
  """
  @behaviour Mesh.Meter.Adapter
  alias Mesh.V1
  alias Mesh.V1.MeterService.Stub

  @statuses %{
    3 => :invalid_settlement,
    4 => :timeout,
    5 => :not_found,
    6 => :conflict,
    8 => :insufficient_funds,
    9 => :invalid_settlement,
    14 => :unavailable
  }

  def connect(opts) do
    timeout = opts[:timeout] || 5_000

    options = [
      adapter: GRPC.Client.Adapters.Mint,
      connect_timeout: timeout,
      adapter_opts: [transport_opts: [timeout: timeout, nodelay: true]]
    ]

    with endpoint when is_binary(endpoint) <- opts[:endpoint],
         {:ok, tls} <- tls_options(opts),
         {:ok, channel} <- GRPC.Stub.connect(endpoint, tls ++ options) do
      {:ok, channel}
    else
      _ -> {:error, :unavailable}
    end
  rescue
    ArgumentError -> {:error, :unavailable}
  catch
    :exit, _ -> {:error, :unavailable}
  end

  @doc false
  def tls_options(opts) do
    ca = tls_path(opts, :tls_ca_file, "CA_FILE")
    cert = tls_path(opts, :tls_cert_file, "CERT_FILE")
    key = tls_path(opts, :tls_key_file, "KEY_FILE")

    case {ca, cert, key} do
      {nil, nil, nil} ->
        {:ok, []}

      {ca, nil, nil} when is_binary(ca) and ca != "" ->
        {:ok, [cred: GRPC.Credential.new(ssl: [verify: :verify_peer, cacertfile: ca])]}

      {ca, cert, key}
      when is_binary(ca) and ca != "" and is_binary(cert) and cert != "" and
             is_binary(key) and key != "" ->
        ssl = [verify: :verify_peer, cacertfile: ca, certfile: cert, keyfile: key]
        {:ok, [cred: GRPC.Credential.new(ssl: ssl)]}

      _ ->
        {:error, :invalid_tls_options}
    end
  end

  defp tls_path(opts, key, suffix) do
    Keyword.get_lazy(opts, key, fn ->
      System.get_env("MESH_METER_TLS_" <> suffix) || System.get_env("MESH_ADAPTER_TLS_" <> suffix)
    end)
  end

  @impl true
  def reserve(params, opts) do
    request = message(V1.ReserveRequest, params)
    basis = message(V1.CostBasis, params.cost_basis)
    request = %{request | subjects: subjects(params.subjects), cost_basis: basis}
    rpc(:reserve, request, opts, Map.get(params, :charge_token))
  end

  @impl true
  def settle(params, opts) do
    request = message(V1.SettleRequest, params)
    events = Enum.map(request.usage_events, &event/1)
    rpc(:settle, %{request | usage_events: events}, opts, Map.get(params, :charge_token))
  end

  @impl true
  def emit_usage(events, opts) do
    request = %V1.EmitUsageRequest{usage_events: Enum.map(events, &event/1)}
    with {:ok, _} <- rpc(:emit_usage, request, opts, nil), do: :ok
  end

  defp message(module, %module{} = value), do: value
  defp message(module, attrs), do: struct(module, attrs)

  defp subjects(path), do: Enum.map(path, &message(V1.Subject, &1))

  defp event(event) do
    request = message(V1.UsageEvent, event)

    kind =
      case Map.get(event, :kind) do
        {kind, data} ->
          usage(kind, data)

        kind when kind in [:turn, :tokens, :infra] ->
          usage(kind, Map.fetch!(event, kind))

        nil ->
          Enum.find_value([:turn, :tokens, :infra], fn k ->
            Map.get(event, k) && usage(k, Map.fetch!(event, k))
          end)
      end

    %{request | subjects: subjects(request.subjects), kind: kind}
  end

  defp usage(:tokens, data), do: {:tokens, message(V1.TokenUsage, data)}
  defp usage(:turn, data), do: {:turn, message(V1.TurnUsage, data)}
  defp usage(:infra, data), do: {:infra, message(V1.InfraUsage, data)}

  defp rpc(method, request, opts, token) do
    stub = opts[:stub] || Stub
    call_opts = [timeout: opts[:timeout] || 5_000]

    call_opts =
      case Enum.find([token, opts[:charge_token]], &(is_binary(&1) and &1 != "")) do
        nil -> call_opts
        value -> Keyword.put(call_opts, :metadata, %{"x-mesh-charge-token" => value})
      end

    auth =
      opts[:auth_token] || System.get_env("MESH_METER_AUTH_TOKEN") ||
        System.get_env("MESH_ADAPTER_AUTH_TOKEN")

    call_opts =
      if is_binary(auth) and auth != "" do
        metadata = Map.put(call_opts[:metadata] || %{}, "authorization", "Bearer " <> auth)
        Keyword.put(call_opts, :metadata, metadata)
      else
        call_opts
      end

    case invoke(fn channel -> apply(stub, method, [channel, request, call_opts]) end, opts) do
      {:ok, response} ->
        {:ok, Map.drop(response, [:__struct__, :__protobuf__, :__unknown_fields__])}

      {:error, %GRPC.RPCError{status: 9, message: "fenced:" <> _}} ->
        {:error, :fenced}

      {:error, %GRPC.RPCError{status: status}} ->
        {:error, Map.get(@statuses, status, :unavailable)}

      _ ->
        {:error, :unavailable}
    end
  catch
    :exit, _ -> {:error, :unavailable}
  end

  defp invoke(call, opts) do
    if channel = opts[:channel] do
      call.(channel)
    else
      with {:ok, channel} <- connect(opts) do
        try do
          call.(channel)
        after
          GRPC.Stub.disconnect(channel)
        end
      end
    end
  end
end
