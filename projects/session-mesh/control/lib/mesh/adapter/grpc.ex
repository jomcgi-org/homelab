defmodule Mesh.Adapter.GRPC do
  @moduledoc "Unary RuntimeService bridge. Accepts a shared channel or a configured endpoint."
  @behaviour Mesh.Runtime
  alias Mesh.V1
  alias Mesh.V1.RuntimeService.Stub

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
      {:ok, verified, response.session_epoch || 0}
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
    rpc(&Stub.wake/3, request, opts)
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
    :exit, _ -> {:error, :unavailable}
  end
end
