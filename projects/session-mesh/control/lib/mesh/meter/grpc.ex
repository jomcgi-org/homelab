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
         {:ok, auth} <- auth_token(opts),
         :ok <- transport(opts, [auth, opts[:charge_token]]),
         {:ok, tls} <- tls_options(opts),
         {:ok, channel} <- GRPC.Stub.connect(endpoint, tls ++ options) do
      {:ok, channel}
    else
      {:error, :tls_required} = error -> error
      _ -> {:error, :unavailable}
    end
  rescue
    ArgumentError -> {:error, :unavailable}
  catch
    :exit, _ -> {:error, :unavailable}
  end

  defp auth_token(opts) do
    dir = opts[:auth_token_dir] || System.get_env("MESH_METER_AUTH_TOKEN_DIR")
    holder = opts[:holder_id] || System.get_env("MESH_HOLDER_ID")

    cond do
      is_binary(opts[:auth_token]) ->
        {:ok, opts[:auth_token]}

      dir not in [nil, ""] and holder not in [nil, ""] ->
        # Read on each call so a projected Secret can rotate on a live channel.
        # A missing holder key must never select a shared credential.
        with true <- Mesh.Meter.ChargeToken.opaque_id?(holder) and holder not in [".", ".."],
             {:ok, data} <- File.read(Path.join(dir, holder)),
             token = String.trim(data),
             true <- Regex.match?(~r/\A[!-~]+\z/, token) do
          {:ok, token}
        else
          _ -> {:error, :unavailable}
        end

      true ->
        {:ok, System.get_env("MESH_METER_AUTH_TOKEN") || System.get_env("MESH_ADAPTER_AUTH_TOKEN")}
    end
  end

  # Check both connection setup and each dispatch. A reused channel can
  # receive its first charge token long after the broker starts.
  defp transport(opts, credentials) do
    channel = opts[:channel]
    endpoint = if is_map(channel), do: Map.get(channel, :host), else: opts[:endpoint]

    local =
      is_binary(endpoint) and
        Regex.match?(~r/\A(?:(?:127\.0\.0\.1|localhost|\[::1\])(?::[0-9]+)?|::1)\z/, endpoint)

    cond do
      not Enum.any?(credentials, &(is_binary(&1) and &1 != "")) -> :ok
      local or opts[:allow_insecure_local] == true -> :ok
      is_nil(endpoint) and not is_map(channel) and not is_nil(opts[:stub]) -> :ok
      is_nil(channel) and match?({:ok, [cred: _]}, tls_options(opts)) -> :ok
      verified_channel?(channel) -> :ok
      true -> {:error, :tls_required}
    end
  end

  defp verified_channel?(%{scheme: "https", cred: %{ssl: ssl}}) when is_list(ssl) do
    ssl[:verify] == :verify_peer and is_binary(ssl[:cacertfile]) and ssl[:cacertfile] != ""
  end

  defp verified_channel?(_), do: false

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
    with {:ok, auth} <- auth_token(opts),
         :ok <- transport(opts, [auth, token, opts[:charge_token]]) do
      dispatch(method, request, opts, token, auth)
    end
  end

  defp dispatch(method, request, opts, token, auth) do
    stub = opts[:stub] || Stub
    call_opts = [timeout: opts[:timeout] || 5_000]

    call_opts =
      case Enum.find([token, opts[:charge_token]], &(is_binary(&1) and &1 != "")) do
        nil -> call_opts
        value -> Keyword.put(call_opts, :metadata, %{"x-mesh-charge-token" => value})
      end

    call_opts =
      if is_binary(auth) and auth != "" do
        metadata = Map.put(call_opts[:metadata] || %{}, "authorization", "Bearer " <> auth)
        Keyword.put(call_opts, :metadata, metadata)
      else
        call_opts
      end

    result = invoke(fn channel -> apply(stub, method, [channel, request, call_opts]) end, opts)

    case result do
      {:error, :tls_required} = error ->
        error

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
