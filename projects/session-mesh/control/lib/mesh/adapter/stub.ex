defmodule Mesh.Adapter.Stub do
  @moduledoc "In-memory RuntimeService for local development and conformance tests."
  use Agent
  @behaviour Mesh.Runtime

  def start_link(opts \\ []) do
    Agent.start_link(
      fn ->
        %{tokens: Map.new(opts[:tokens] || []), endpoints: %{}, routes: %{}, wakes: []}
      end,
      Keyword.take(opts, [:name])
    )
  end

  def put_token(server, credential, %Mesh.Principal{} = principal, opts \\ []) do
    token = {principal, Keyword.get(opts, :session_epoch, 0)}
    Agent.update(server, &put_in(&1.tokens[credential], token))
  end

  def put_endpoint(server, tenant, uid, endpoint),
    do: Agent.update(server, &put_in(&1.endpoints[{tenant, uid}], endpoint))

  def put_route(server, tenant, id, route),
    do: Agent.update(server, &put_in(&1.routes[{tenant, id}], route))

  def wakes(server), do: Agent.get(server, &Enum.reverse(&1.wakes))

  @impl true
  def verify_caller(credential, opts) do
    with {:ok, principal, _} <- verify_caller_with_epoch(credential, opts), do: {:ok, principal}
  end

  @impl true
  def verify_caller_with_epoch(credential, opts) do
    case fetch(opts, :tokens, credential, :unauthorized) do
      {:ok, {principal, epoch}} -> {:ok, principal, epoch}
      {:ok, principal} -> {:ok, principal, 0}
      error -> error
    end
  end

  @impl true
  def resolve_endpoint(tenant, uid, opts), do: fetch(opts, :endpoints, {tenant, uid}, :not_found)

  @impl true
  def lookup_route(tenant, id, opts), do: fetch(opts, :routes, {tenant, id}, :not_found)

  @impl true
  def wake(tenant, uid, activation, opts) do
    key = {tenant, uid, activation}
    Agent.update(server(opts), &%{&1 | wakes: [key | &1.wakes]})
    resumed = activation <> "-resumed"

    {:ok,
     %{
       activation_id: resumed,
       resumed_from: activation,
       runtime_binding: %{actor_uid: uid, activation_id: resumed, runtime_ref: "local"}
     }}
  end

  defp fetch(opts, collection, key, error) do
    case Agent.get(server(opts), &Map.fetch(&1[collection], key)) do
      :error -> {:error, error}
      result -> result
    end
  end

  defp server(opts), do: Keyword.get(opts, :server, __MODULE__)
end
