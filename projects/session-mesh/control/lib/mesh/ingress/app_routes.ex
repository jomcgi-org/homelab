defmodule Mesh.Ingress.AppRoutes do
  @moduledoc """
  Lets a service start apps in the zones that it manages and give each app a
  route with an explicit audience. `app_routes.managed_zones` maps the zone of a
  caller to those target zones. Without an entry, a caller manages nothing.

  An app `<zone>/<name>` has one word route for each endpoint. A repeated call
  returns that route, and a call with another audience changes it. The epoch
  goes up then, which cuts the open streams, so a person who is no longer in the
  audience loses the app at once.

  The hex route of a managed app comes from the runtime, which knows no
  audience. `hidden?/2` lets `Mesh.RouteSync` refuse it, also when a peer or the
  store supplies it. No alias can name a managed app.
  """
  alias Mesh.{Audit, Provisioner, RouteSync}
  alias Mesh.Ingress.{Hostname, Launcher}

  @fields ~w(zone name allow_groups endpoint route_id)
  @audience [:allow_principals, :allow_groups, :allow_zones]
  # What makes two routes the same app. The audience is not in this list, so a
  # second audience changes the route and leaves no wider one behind.
  @app [:tenant_id, :owner_actor_id, :owner_zone, :endpoint_name]
  @same [:owner_actor_uid | @app]
  @max_groups 64
  @attempts 3

  @type request :: %{
          zone: String.t(),
          name: String.t(),
          allow_groups: [String.t()],
          endpoint: String.t(),
          route_id: String.t() | nil
        }

  @doc "Whether the configuration permits this API."
  @spec enabled?(map()) :: boolean()
  def enabled?(ingress), do: ingress.enabled and ingress.app_routes.enabled

  @doc "Each zone where a service may start apps."
  @spec managed_zones(keyword()) :: [String.t()]
  def managed_zones(opts) do
    case opts[:config] do
      %{wedges: %{ingress: %{app_routes: %{enabled: true, managed_zones: zones}}}} ->
        zones |> Map.values() |> Enum.concat() |> Enum.uniq()

      _ ->
        []
    end
  end

  @spec managed_zone?(String.t(), keyword()) :: boolean()
  def managed_zone?(zone, opts), do: zone in managed_zones(opts)

  @doc """
  Whether a route must stay hidden: its zone is one of `managed_zones`, and it
  is either a named alias or has no audience that could limit it.
  """
  @spec hidden?(map(), [String.t()]) :: boolean()
  def hidden?(route, managed_zones) do
    route[:owner_zone] in managed_zones and
      (route[:route_kind] == :named or Enum.all?(@audience, &is_nil(route[&1])))
  end

  @doc "Read the JSON body of a request. It must have no unknown field."
  @spec parse(term()) :: {:ok, request()} | {:error, :invalid_request}
  def parse(%{"zone" => zone, "name" => name, "allow_groups" => groups} = params) do
    endpoint = Map.get(params, "endpoint", "http")
    id = params["route_id"]

    if Map.keys(params) -- @fields == [] and matches?(zone, ~r/\A[A-Za-z0-9_.-]{1,64}\z/) and
         Launcher.valid_name?(name) and groups?(groups) and
         matches?(endpoint, ~r/\A[A-Za-z0-9_.-]{1,64}\z/) and
         (is_nil(id) or matches?(id, ~r/\A[a-z0-9-]{1,63}\z/)) do
      {:ok,
       %{
         zone: zone,
         name: name,
         allow_groups: Enum.uniq(groups),
         endpoint: endpoint,
         route_id: id
       }}
    else
      {:error, :invalid_request}
    end
  end

  def parse(_), do: {:error, :invalid_request}

  # A route without a list admits each caller that the policy permits, so the
  # list must name someone. The app gets the matched groups in one header with
  # commas between them, so a name must not have a comma.
  defp groups?(groups) do
    is_list(groups) and length(groups) in 1..@max_groups and
      Enum.all?(groups, fn group ->
        is_binary(group) and String.valid?(group) and byte_size(group) <= 256 and
          String.trim(group) == group and Regex.match?(~r/\A[^,[:cntrl:]]+\z/u, group)
      end)
  end

  defp matches?(value, pattern), do: is_binary(value) and Regex.match?(pattern, value)

  @doc """
  Start or wake the app and return its route. The caller must be authenticated.
  This can take as long as a cold wake.
  """
  @spec ensure(Mesh.Principal.t(), request(), keyword()) :: {:ok, map()} | {:error, atom()}
  def ensure(caller, request, opts) do
    app = %{zone: request.zone, name: request.name}

    with :ok <- managed(caller, request.zone, opts),
         :ok <- expected(caller, request, opts),
         :ok <- audit("app_start", caller, app, opts),
         {:ok, binding} <- provision(caller, request, opts) do
      RouteSync.recover_routes(caller.tenant_id, {:owner, binding.actor_uid}, opts)
      bind(caller, request, grant(caller, request, binding, opts), opts, @attempts)
    end
  end

  @doc """
  Retire the route of a managed app. The app keeps its state. Any other route is
  `:not_found`, so a caller cannot learn that it exists.
  """
  @spec remove(Mesh.Principal.t(), String.t(), keyword()) :: :ok | {:error, atom()}
  def remove(caller, id, opts) do
    RouteSync.recover_routes(caller.tenant_id, {:route, id}, opts)

    with {:ok, route} <- managed_route(caller, id, opts),
         event = %{route_id: id, target_id: route.owner_actor_uid, zone: route.owner_zone},
         :ok <- audit("app_remove", caller, event, opts),
         {:ok, _} <- RouteSync.revoke_route(caller.tenant_id, id, opts) do
      # RouteSync ignores a revocation that is older than the grant.
      case managed_route(caller, id, opts) do
        {:error, :not_found} -> :ok
        {:ok, _} -> {:error, :unavailable}
      end
    end
  end

  # An alias belongs to a tenant admin, so it is not a route of this API.
  defp managed_route(%{tenant_id: tenant} = caller, id, opts) do
    lookup = opts |> Keyword.delete(:runtime_fallback) |> Keyword.put(:tenant_id, tenant)

    with {:ok, %{tenant_id: ^tenant, route_kind: :ephemeral} = route} <-
           RouteSync.lookup_route(id, lookup),
         :ok <- managed(caller, route.owner_zone, opts) do
      {:ok, route}
    else
      _ -> {:error, :not_found}
    end
  end

  defp managed(caller, zone, opts) do
    zones = opts[:config].wedges.ingress.app_routes.managed_zones
    if zone in Map.get(zones, caller.zone, []), do: :ok, else: {:error, :forbidden}
  end

  # A route ID that is not of this app must not wake the app.
  defp expected(_, %{route_id: nil}, _), do: :ok

  defp expected(caller, %{route_id: id} = request, opts) do
    RouteSync.recover_routes(caller.tenant_id, {:route, id}, opts)
    if find(id, app(caller, request, opts), @app, opts), do: :ok, else: {:error, :not_found}
  end

  defp app(caller, request, opts) do
    %{
      tenant_id: caller.tenant_id,
      shard: opts[:shard] || "a",
      owner_actor_id: request.zone <> "/" <> request.name,
      owner_zone: request.zone,
      endpoint_name: request.endpoint
    }
  end

  defp provision(caller, %{zone: zone, name: name}, opts) do
    server = Keyword.take(opts, [:provisioner])

    case Provisioner.ensure_actor(caller.tenant_id, zone <> "/" <> name, zone, server) do
      {:ok, %{actor_uid: uid, activation_id: id} = binding}
      when is_binary(uid) and uid != "" and is_binary(id) and id != "" ->
        {:ok, binding}

      {:error, :overloaded} = error ->
        error

      _ ->
        {:error, :unavailable}
    end
  end

  # The route has no address. The ingress resolves the endpoint on the first
  # request, as for each other route with a selector. The runtime target tells
  # RouteSync that this activation is only a start value, so a later wake of the
  # app does not leave the route on an old one.
  defp grant(caller, request, binding, opts) do
    Map.merge(app(caller, request, opts), %{
      owner_actor_uid: binding.actor_uid,
      activation_id: binding.activation_id,
      runtime_ref: Map.get(binding, :runtime_ref),
      endpoint_verified_at_ms: nil,
      upstream_url: nil,
      parked: false,
      allow_principals: nil,
      allow_groups: request.allow_groups,
      # The caller itself must reach the app, for example to write its files.
      allow_zones: [caller.zone]
    })
  end

  # Another replica can create or change the route first. Read it again then.
  defp bind(caller, request, grant, opts, attempts) do
    result =
      case find(request.route_id, grant, @same, opts) do
        nil when is_binary(request.route_id) -> {:error, :not_found}
        nil -> create(caller, request, grant, opts)
        route -> update(caller, request, route, grant, opts)
      end

    case result do
      {:ok, route} ->
        cond do
          same_audience?(route, grant) -> {:ok, route}
          attempts > 1 -> bind(caller, request, grant, opts, attempts - 1)
          true -> {:error, :unavailable}
        end

      {:error, reason}
      when reason in [:route_id_reused, :stale_route_epoch] and attempts > 1 ->
        bind(caller, request, grant, opts, attempts - 1)

      error ->
        error
    end
  end

  # A word route of the app without an audience is hidden. An update gives it one.
  defp find(id, grant, same, opts) do
    RouteSync.list_routes([include_hidden: true] ++ opts)
    |> Enum.filter(fn route ->
      route.route_kind == :ephemeral and Hostname.word_route_id?(route.route_id, grant.shard) and
        id in [nil, route.route_id] and Enum.all?(same, &(route[&1] == grant[&1]))
    end)
    |> Enum.min_by(& &1.route_id, fn -> nil end)
  end

  defp create(caller, request, grant, opts) do
    ingress = opts[:config].wedges.ingress

    id =
      Hostname.mint_route_id(:words,
        shard: grant.shard,
        taken?: &RouteSync.route_id_taken?(&1, opts),
        reserved_aliases: Hostname.reserved_aliases(ingress)
      )

    with :ok <- audit("app_bind", caller, event(request, grant, id), opts),
         {:ok, route} <- RouteSync.ensure_word_route(Map.put(grant, :route_id, id), @same, opts),
         :ok <- reused(caller, request, route, id, opts),
         do: {:ok, route}
  end

  # The record of the bind has the ID that this call proposed. If another call
  # was first, that ID has no route, so a second record names the one in use.
  defp reused(_, _, %{route_id: id}, id, _), do: :ok

  defp reused(caller, request, route, _, opts),
    do: audit("app_reuse", caller, event(request, route, route.route_id), opts)

  defp update(caller, request, route, grant, opts) do
    if same_audience?(route, grant) do
      {:ok, route}
    else
      next = route |> Map.merge(grant) |> Map.put(:route_epoch, route.route_epoch + 1)

      with :ok <- audit("app_update", caller, event(request, grant, route.route_id), opts),
           do: RouteSync.put_route(next, opts)
    end
  end

  defp event(request, grant, id) do
    %{route_id: id, target_id: grant.owner_actor_uid, zone: request.zone, name: request.name}
  end

  # The order of a list does not change who may enter.
  defp same_audience?(left, right) do
    Enum.all?(@audience, fn key ->
      {a, b} = {left[key], right[key]}
      a == b or (is_list(a) and is_list(b) and Enum.sort(a) == Enum.sort(b))
    end)
  end

  # MESH-12: without an audit record there is no change, and a record must name
  # the tenant and the caller.
  defp audit(operation, caller, event, opts) do
    if Audit.valid_id?(:tenant_id, caller.tenant_id) and
         Audit.valid_id?(:actor_id, caller.actor_id) do
      identity = %{
        tenant_id: caller.tenant_id,
        actor_id: caller.actor_id,
        operation: operation
      }

      Audit.record(:admin, Map.merge(event, identity),
        server: opts[:audit_server] || Audit,
        metrics_table: opts[:metrics_table]
      )
    else
      {:error, :unauditable_identity}
    end
  end
end
