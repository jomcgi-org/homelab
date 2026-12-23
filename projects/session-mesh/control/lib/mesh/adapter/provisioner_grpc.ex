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

    case rpc(&Stub.ensure_actor/3, request, opts) do
      {:ok, %{runtime_binding: %{actor_uid: ^uid, activation_id: id, runtime_ref: ref}}}
      when is_binary(id) and id != "" and is_binary(ref) and ref != "" ->
        {:ok, %{actor_uid: uid, activation_id: id, runtime_ref: ref}}

      {:ok, _} ->
        {:error, :not_found}

      error ->
        error
    end
  end

  @impl true
  def suspend(tenant, uid, activation, opts) do
    request = %V1.SuspendRequest{tenant_id: tenant, actor_uid: uid, activation_id: activation}
    with {:ok, _} <- rpc(&Stub.suspend/3, request, opts), do: {:ok, %{}}
  end

  defp rpc(method, request, opts) do
    timeout = opts[:timeout] || 5_000

    result =
      cond do
        opts[:channel] ->
          method.(opts[:channel], request, timeout: timeout)

        is_binary(opts[:endpoint]) ->
          with {:ok, channel} <-
                 GRPC.Stub.connect(opts[:endpoint],
                   adapter: GRPC.Client.Adapters.Mint,
                   connect_timeout: timeout,
                   adapter_opts: [transport_opts: [timeout: timeout]]
                 ) do
            try do
              method.(channel, request, timeout: timeout)
            after
              GRPC.Stub.disconnect(channel)
            end
          end

        true ->
          {:error, :unavailable}
      end

    case result do
      {:ok, _} = response -> response
      {:error, %GRPC.RPCError{status: 4}} -> {:error, :timeout}
      {:error, %GRPC.RPCError{status: 5}} -> {:error, :not_found}
      {:error, %GRPC.RPCError{status: status}} when status in [7, 16] -> {:error, :unauthorized}
      _ -> {:error, :unavailable}
    end
  catch
    :exit, {:timeout, _} -> {:error, :timeout}
    :exit, _ -> {:error, :unavailable}
  end
end
