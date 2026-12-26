defmodule Mesh.Adapter.GRPC do
  @moduledoc """
  Unary RuntimeService bridge. Accepts a shared channel or a configured endpoint.
  With `:pool`, calls to the endpoint share the channels of `Mesh.Adapter.GRPC.Pool`.
  """
  @behaviour Mesh.Runtime
  alias Mesh.Adapter.GRPC.Pool
  alias Mesh.V1
  alias Mesh.V1.RuntimeService.Stub

  # The server enforces the deadline first. Past this margin the channel is lost.
  @grace_ms 500
  # grpc 1.0.3 reports a request that a closed connection refused in this form.
  @refused "error occurred while receiving data"

  @impl true
  def verify_caller(credential, opts) do
    with {:ok, principal, _} <- verify_caller_with_epoch(credential, opts), do: {:ok, principal}
  end

  @impl true
  def verify_caller_with_epoch(credential, opts) do
    request = %V1.VerifyCallerRequest{credential: credential}

    with {:ok, %{principal: %{expires_at: %{seconds: seconds}} = principal} = response} <-
           rpc(&Stub.verify_caller/3, request, opts),
         {:ok, verified} <- Mesh.Principal.from_verified(%{principal | expires_at: seconds}) do
      {:ok, verified, response.session_epoch}
    else
      {:ok, _} -> {:error, :unauthorized}
      error -> error
    end
  end

  @impl true
  def resolve_endpoint(tenant, uid, opts) do
    request = %V1.ResolveEndpointRequest{
      tenant_id: tenant,
      actor_uid: uid,
      activation_id: opts[:activation_id] || "",
      endpoint: opts[:endpoint_name] || ""
    }

    with {:ok, %{runtime_binding: %{actor_uid: ^uid, activation_id: activation}} = endpoint} <-
           rpc(&Stub.resolve_endpoint/3, request, opts),
         true <- is_nil(opts[:activation_id]) or opts[:activation_id] == activation do
      {:ok, endpoint}
    else
      {:error, _} = error -> error
      _ -> {:error, :not_found}
    end
  end

  @impl true
  def lookup_route(tenant, id, opts) do
    request = %V1.LookupRouteRequest{tenant_id: tenant, route_id: id}

    case rpc(&Stub.lookup_route/3, request, opts) do
      {:ok, %{tenant_id: ^tenant}} = result -> result
      {:ok, _} -> {:error, :not_found}
      error -> error
    end
  end

  @impl true
  def wake(tenant, uid, activation, opts) do
    request = %V1.WakeRequest{tenant_id: tenant, actor_uid: uid, activation_id: activation}

    with {:ok, response} <- rpc(&Stub.wake/3, request, opts),
         {:ok, %{runtime_binding: binding}} <- validate_wake(response, uid, activation) do
      # A restore may mint a new activation. Accept it only if the runtime
      # independently resolves that exact binding as the current live run.
      if binding.activation_id == activation do
        {:ok, response}
      else
        lookup = Keyword.put(opts, :activation_id, binding.activation_id)

        case resolve_endpoint(tenant, uid, lookup) do
          {:ok, %{runtime_binding: ^binding, parked: false}} -> {:ok, response}
          _ -> {:error, :invalid_wake_response}
        end
      end
    end
  end

  @doc false
  def validate_wake(response, uid, requested) do
    with %{runtime_binding: %{actor_uid: ^uid, activation_id: id} = binding} <- response,
         true <- Enum.all?([uid, requested, id], &nonempty?/1),
         true <- not Map.has_key?(binding, :runtime_ref) or nonempty?(binding.runtime_ref) do
      {:ok, response}
    else
      _ -> {:error, :invalid_wake_response}
    end
  end

  defp nonempty?(value), do: is_binary(value) and String.valid?(value) and String.trim(value) != ""

  @doc false
  def bearer_transport(opts, call_opts, ca), do: bearer_transport(opts, call_opts, ca, false)

  defp bearer_transport(opts, call_opts, ca, caller_credential?) do
    channel = opts[:channel]
    host = if is_map(channel), do: Map.get(channel, :host), else: opts[:endpoint]

    cond do
      opts[:allow_insecure_local] == true -> :ok
      not caller_credential? and is_nil(call_opts[:metadata]) -> :ok
      loopback?(host) and (is_nil(channel) or not caller_credential?) -> :ok
      is_nil(channel) and nonempty?(ca) -> :ok
      verified_channel?(channel) -> :ok
      true -> {:error, :tls_required}
    end
  end

  defp loopback?(host) when is_binary(host),
    do: Regex.match?(~r/\A(?:(?:127\.0\.0\.1|localhost|\[::1\])(?::[0-9]+)?|::1)\z/, host)

  defp loopback?(_), do: false

  defp verified_channel?(%{scheme: "https", cred: %{ssl: ssl}}) when is_list(ssl),
    do: ssl[:verify] == :verify_peer and nonempty?(ssl[:cacertfile])

  defp verified_channel?(_), do: false

  defp rpc(method, request, opts) do
    timeout = opts[:timeout] || 5_000
    call_opts = call_opts(opts, timeout)

    ca = tls_path(opts, :tls_ca_file, "CA_FILE")
    # VerifyCaller carries a secret in the message even without service metadata.
    caller_credential? =
      match?(%V1.VerifyCallerRequest{credential: c} when c not in [nil, ""], request)

    transport = bearer_transport(opts, call_opts, ca, caller_credential?)

    result =
      cond do
        transport != :ok ->
          transport

        opts[:channel] ->
          method.(opts[:channel], request, call_opts)

        is_binary(opts[:endpoint]) ->
          call = fn channel, left ->
            method.(channel, request, Keyword.put(call_opts, :timeout, left))
          end

          # A CA in the options says nothing about a channel that is already open.
          trusted? = fn channel ->
            verified_channel?(channel) or
              bearer_transport(opts, call_opts, nil, caller_credential?) == :ok
          end

          dispatch(call, trusted?, opts, now() + timeout, [])

        true ->
          {:error, :unavailable}
      end

    case result do
      {:ok, _} = response -> response
      {:error, reason} = error when reason in [:tls_required, :timeout] -> error
      {:error, %GRPC.RPCError{status: 4}} -> {:error, :timeout}
      {:error, %GRPC.RPCError{status: 5}} -> {:error, :not_found}
      {:error, %GRPC.RPCError{status: status}} when status in [7, 16] -> {:error, :unauthorized}
      _ -> {:error, :unavailable}
    end
  catch
    :exit, _ -> {:error, :unavailable}
  end

  # Try two pooled channels, then a connection of its own. A repeat is safe:
  # three of the calls only read, and repeated wakes share one wake.
  defp dispatch(call, trusted?, opts, deadline, tried) do
    left = max(deadline - now(), 1)
    channel = if length(tried) < 2, do: Pool.checkout(opts[:pool], opts[:endpoint], tried)

    if channel && trusted?.(channel) do
      case bounded(fn -> call.(channel, left) end, left + @grace_ms) do
        {:lost, reason} ->
          Pool.report(opts[:pool], channel.ref, reason)

          if reason == :timeout,
            do: {:error, :timeout},
            else: dispatch(call, trusted?, opts, deadline, [channel.ref | tried])

        result ->
          result
      end
    else
      with {:ok, channel} <- connect(opts, left) do
        try do
          call.(channel, left)
        after
          GRPC.Stub.disconnect(channel)
        end
      end
    end
  end

  # The Mint adapter waits for a reply without a limit. On a long-lived channel
  # a peer that vanished would hold the caller, so a worker bounds the wait.
  defp bounded(call, limit) do
    caller = self()

    task =
      Task.async(fn ->
        result =
          try do
            call.()
          catch
            kind, reason -> {:lost, {kind, reason}}
          end

        # A refused request leaves its response process behind.
        {:links, links} = Process.info(self(), :links)

        for pid <- links, is_pid(pid) and pid != caller do
          Process.unlink(pid)
          Process.exit(pid, :kill)
        end

        result
      end)

    case Task.yield(task, limit) || Task.shutdown(task, :brutal_kill) do
      nil -> {:lost, :timeout}
      {:exit, reason} -> {:lost, reason}
      {:ok, {:error, %GRPC.RPCError{status: 2, message: @refused <> _}}} -> {:lost, :refused}
      {:ok, {:error, reason}} when not is_struct(reason, GRPC.RPCError) -> {:lost, reason}
      {:ok, result} -> result
    end
  end

  @doc false
  def connect(opts, timeout, extra \\ []) do
    with {:ok, tls} <- tls_options(opts, tls_path(opts, :tls_ca_file, "CA_FILE")) do
      GRPC.Stub.connect(
        opts[:endpoint],
        extra ++
          tls ++
          [
            adapter: GRPC.Client.Adapters.Mint,
            connect_timeout: timeout,
            adapter_opts: [transport_opts: [timeout: timeout, nodelay: true]]
          ]
      )
    end
  end

  defp now, do: System.monotonic_time(:millisecond)

  defp call_opts(opts, timeout) do
    auth =
      opts[:auth_token] || System.get_env("MESH_RUNTIME_AUTH_TOKEN") ||
        System.get_env("MESH_ADAPTER_AUTH_TOKEN")

    if is_binary(auth) and auth != "",
      do: [timeout: timeout, metadata: %{"authorization" => "Bearer " <> auth}],
      else: [timeout: timeout]
  end

  defp tls_options(opts, ca) do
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
      System.get_env("MESH_RUNTIME_TLS_" <> suffix) ||
        System.get_env("MESH_ADAPTER_TLS_" <> suffix)
    end)
  end
end
