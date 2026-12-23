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

  def put_token(server, credential, %Mesh.Principal{} = principal),
    do: Agent.update(server, &put_in(&1.tokens[credential], principal))

  def put_endpoint(server, tenant, uid, endpoint),
    do: Agent.update(server, &put_in(&1.endpoints[{tenant, uid}], endpoint))

  def put_route(server, tenant, id, route),
    do: Agent.update(server, &put_in(&1.routes[{tenant, id}], route))

  def wakes(server), do: Agent.get(server, &Enum.reverse(&1.wakes))

  @impl true
  def verify_caller(credential, opts), do: fetch(opts, :tokens, credential, :unauthorized)

  @impl true
  def resolve_endpoint(tenant, uid, opts), do: fetch(opts, :endpoints, {tenant, uid}, :not_found)

  @impl true
  def lookup_route(tenant, id, opts), do: fetch(opts, :routes, {tenant, id}, :not_found)

  @impl true
  def wake(tenant, uid, activation, opts) do
    key = {tenant, uid, activation}
    Agent.update(server(opts), &%{&1 | wakes: [key | &1.wakes]})
    {:ok, %{activation_id: activation}}
  end

  defp fetch(opts, collection, key, error) do
    case Agent.get(server(opts), &Map.fetch(&1[collection], key)) do
      :error -> {:error, error}
      result -> result
    end
  end

  defp server(opts), do: Keyword.get(opts, :server, __MODULE__)
end
