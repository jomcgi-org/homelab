defmodule Mesh.Adapter.ProvisionerGRPC do
  @moduledoc "Unary ProvisionerService client for a shared channel or a configured endpoint."
  @behaviour Mesh.Provisioner
  alias Mesh.V1
  alias Mesh.V1.ProvisionerService.Stub

  @impl true
  def ensure_actor(tenant, uid, _zone, opts) do
    request = %V1.EnsureActorRequest{
      tenant_id: tenant,
      actor_id: uid,
      request_id:
        opts[:request_id] || Base.url_encode64(:crypto.strong_rand_bytes(16), padding: false)
    }

    with {:ok, response} <- rpc(&Stub.ensure_actor/3, request, opts) do
      case response do
        %{runtime_binding: %{actor_uid: actual, activation_id: id, runtime_ref: ref}}
        when is_binary(id) and id != "" and is_binary(ref) and ref != "" ->
          if same_actor?(uid, actual),
            do: {:ok, %{actor_uid: actual, activation_id: id, runtime_ref: ref}},
            else: {:error, :not_found}

        _ ->
          {:error, :not_found}
      end
    end
  end

  # The runtime chooses the UID of a qualified <zone>/<name>. A bare ID is
  # already a UID, so the runtime must return the same one.
  defp same_actor?(uid, actual) do
    if String.contains?(uid, "/"),
      do: is_binary(actual) and Regex.match?(~r/\A[^\s\/]+\z/, actual),
      else: actual == uid
  end

  @impl true
  def suspend(tenant, uid, activation, opts) do
    request = %V1.SuspendRequest{tenant_id: tenant, actor_uid: uid, activation_id: activation}
    with {:ok, _} <- rpc(&Stub.suspend/3, request, opts), do: {:ok, %{}}
  end

  defp rpc(method, request, opts) do
    timeout = opts[:timeout] || 5_000
    call_opts = call_opts(opts, timeout)

    ca = tls_path(opts, :tls_ca_file, "CA_FILE")
    transport = Mesh.Adapter.GRPC.bearer_transport(opts, call_opts, ca)

    result =
      cond do
        transport != :ok ->
          transport

        opts[:channel] ->
          method.(opts[:channel], request, call_opts)

        is_binary(opts[:endpoint]) ->
          with {:ok, tls} <- tls_options(opts, ca),
               {:ok, channel} <-
                 GRPC.Stub.connect(
                   opts[:endpoint],
                   tls ++
                     [
                       adapter: GRPC.Client.Adapters.Mint,
                       connect_timeout: timeout,
                       adapter_opts: [transport_opts: [timeout: timeout]]
                     ]
                 ) do
            try do
              method.(channel, request, call_opts)
            after
              GRPC.Stub.disconnect(channel)
            end
          end

        true ->
          {:error, :unavailable}
      end

    case result do
      {:ok, _} = response -> response
      {:error, :tls_required} = error -> error
      {:error, %GRPC.RPCError{status: 4}} -> {:error, :timeout}
      {:error, %GRPC.RPCError{status: 5}} -> {:error, :not_found}
      {:error, %GRPC.RPCError{status: status}} when status in [7, 16] -> {:error, :unauthorized}
      _ -> {:error, :unavailable}
    end
  catch
    :exit, {:timeout, _} -> {:error, :timeout}
    :exit, _ -> {:error, :unavailable}
  end

  defp call_opts(opts, timeout) do
    auth =
      opts[:auth_token] || System.get_env("MESH_PROVISIONER_AUTH_TOKEN") ||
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
      System.get_env("MESH_PROVISIONER_TLS_" <> suffix) ||
        System.get_env("MESH_ADAPTER_TLS_" <> suffix)
    end)
  end
end
