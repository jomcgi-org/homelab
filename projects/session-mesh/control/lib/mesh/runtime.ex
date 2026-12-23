defmodule Mesh.Runtime do
  @moduledoc "Runtime boundary. Credentials always go to VerifyCaller before use."
  alias Mesh.{Adapter, Principal}

  @type result :: {:ok, map()} | {:error, atom()}
  @callback verify_caller(binary(), keyword()) :: {:ok, Principal.t()} | {:error, atom()}
  @callback resolve_endpoint(binary(), binary(), keyword()) :: result()
  @callback lookup_route(binary(), binary(), keyword()) :: result()
  @callback wake(binary(), binary(), binary(), keyword()) :: result()

  def adapter(opts) do
    Keyword.get_lazy(opts, :runtime, fn ->
      case Keyword.fetch!(opts, :config).adapters.runtime do
        %{transport: :stub} -> {Adapter.Stub, [server: opts[:stub] || Adapter.Stub]}
        %{transport: :grpc, endpoint: endpoint} -> {Adapter.GRPC, [endpoint: endpoint]}
      end
    end)
  end

  def verify_caller(credential, opts) when is_binary(credential) and credential != "" do
    {module, runtime_opts} = adapter(opts)

    with {:ok, %Principal{} = principal} <- module.verify_caller(credential, runtime_opts),
         false <- Principal.expired?(principal) do
      {:ok, principal}
    else
      {:error, reason} when reason in [:unavailable, :timeout] -> {:error, :unavailable}
      _ -> {:error, :unauthorized}
    end
  end

  def verify_caller(_, _), do: {:error, :unauthorized}
end
