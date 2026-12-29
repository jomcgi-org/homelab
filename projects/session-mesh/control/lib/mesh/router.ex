defmodule Mesh.Router do
  use Plug.Router
  alias Mesh.{Audit, MCP, Metrics, Policy, Principal, Runtime, RouteSync, Session, SessionSup, StreamProxy}
  alias Mesh.Ingress.{AppRoutes, Browser, EnvoyControl, ExtAuthz, Headers, Hostname, Launcher, LaunchPage, Login, WakeGate}
  alias Mesh.Meter.{Mint, Service}

  # The body of a named route. An upstream URL is not a field: the endpoint is a
  # runtime selector, so a caller cannot point an alias at an arbitrary address.
  @named_fields ~w(tenant owner_actor_uid owner_zone endpoint activation_id allow_principals
                   allow_groups allow_zones rebind source_route_id)

  plug(:match)
  plug(:dispatch)

  @impl Plug
  def call(conn, opts) do
    if opts[:proxy_only] do
      ingress(put_private(conn, :mesh, opts), :proxy)
    else
      super(put_private(conn, :mesh, opts), opts)
    end
  end

  get "/healthz" do
    json(conn, {200, %{status: "ok"}})
  end

  get "/readyz" do
    opts = conn.private.mesh

    cond do
      draining?(opts) -> json(conn, {503, %{status: "draining"}})
      not envoy_ready?(opts) -> json(conn, {503, %{status: "lease_unavailable"}})
      true -> json(conn, {200, %{status: "ok"}})
    end
  end

  # Without a lease, the Envoy of this pod answers 503 to every request. Never
  # check it in /healthz: a restart does not bring the lease back.
  defp envoy_ready?(opts) do
    not EnvoyControl.enabled?(opts) or
      EnvoyControl.lease_valid?(opts[:envoy_control] || EnvoyControl)
  catch
    :exit, _ -> false
  end

  defp draining?(opts) do
    Mesh.Cluster.draining?(opts[:cluster] || Mesh.Cluster)
  catch
    :exit, _ -> true
  end

  post "/explain" do
    opts = conn.private.mesh

    with {:ok, token} <- credential(conn),
         {:ok, body, conn} <- read_body(conn, length: 65_536),
         {:ok, %{"tenant" => tenant, "source" => source, "target" => target}}
         when is_binary(tenant) and is_binary(source) and is_binary(target) <- Jason.decode(body),
         args = ["explain", "--tenant", tenant, source, target],
         opts = Keyword.merge(opts, control_url: false, credential: token),
         {:ok, report} <- Mesh.CLI.run(args, opts) do
      json(conn, {200, Mesh.CLI.printable(report)})
    else
      {:error, :unauthorized} -> json(conn, {401, %{error: :unauthorized}})
      {:error, :forbidden} -> json(conn, {403, %{error: :forbidden}})
      {:error, :not_found} -> json(conn, {404, %{error: :not_found}})
      {:error, reason} when reason in [:audit_unavailable, :unavailable] ->
        json(conn, {503, %{error: reason}})

      _ -> json(conn, {400, %{error: :invalid_arguments}})
    end
  end

  get "/metrics" do
    opts = conn.private.mesh
    body = Metrics.render(metrics_table: opts[:metrics_table], live: opts)

    conn
    |> put_resp_header("content-type", "text/plain; version=0.0.4; charset=utf-8")
    |> send_resp(200, body)
  end

  get "/.well-known/mesh-charge-jwks.json" do
    opts = conn.private.mesh

    if opts[:config].extensions.meter.enabled do
      jwks = Mesh.Keys.jwks(:charge_token, opts[:keys_server] || Mesh.Keys)

      conn
      |> put_resp_header("cache-control", "no-store")
      |> json({200, jwks})
    else
      send_resp(conn, 404, "")
    end
  end

  post "/mcp" do
    opts = conn.private.mesh

    if opts[:config].wedges.coordination.enabled do
      with {:ok, credential} <- credential(conn),
           {:ok, principal, epoch} <- Runtime.verify_caller_with_epoch(credential, opts),
           {:ok, body, conn} <-
             read_body(conn, length: opts[:config].limits.max_payload_bytes + 65_536),
           {:ok, request} <- Jason.decode(body) do
        opts =
          Keyword.merge(opts,
            session_epoch: epoch,
            http_attachment_lease_ms: opts[:config].limits.http_attachment_lease_ms
          )

        response = MCP.handle(request, principal, opts)
        mcp_json(conn, response, request)
      else
        {:more, _, conn} ->
          mcp_json(conn, MCP.error(nil, :overloaded))

        {:error, %Jason.DecodeError{}} ->
          mcp_json(conn, MCP.error(nil, :parse_error))

        {:error, reason} when reason in [:unauthorized, :unavailable] ->
          mcp_json(conn, MCP.error(nil, reason))

        _ ->
          mcp_json(conn, MCP.error(nil, :invalid_request))
      end
    else
      mcp_json(conn, MCP.error(nil, :not_found))
    end
  end

  # The transport is stateless. A 405 tells a Streamable HTTP client that this
  # server has no event stream (GET) and no transport session to end (DELETE).
  match "/mcp" do
    # On a sandbox host this path belongs to the application behind it.
    if sandbox_host?(conn) do
      ingress(conn, :proxy)
    else
      Metrics.request(:mcp, :unknown, 405, conn.private.mesh)

      conn
      |> put_resp_header("allow", "POST")
      |> json({405, %{error: :method_not_allowed}})
    end
  end

  # Admin API of the opt-in named routes.
  put "/routes/named/:name" do
    named_route(conn, name, &put_named/4)
  end

  delete "/routes/named/:name" do
    named_route(conn, name, &delete_named/4)
  end

  # A service starts an app and gives it a route, or removes the route. The
  # public listener never sends these paths here, nor the ones of the named
  # routes. See Mesh.Ingress.EnvoyBootstrap.
  post "/routes/apps" do
    route_api(conn, :app_routes, &ensure_app/3)
  end

  delete "/routes/apps/:route_id" do
    route_api(conn, :app_routes, &remove_app(&1, route_id, &2, &3))
  end

  get "/.mesh/login" do
    ingress(conn, :login)
  end

  get "/.mesh/oauth/callback" do
    ingress(conn, :oauth_callback)
  end

  get "/.mesh/callback" do
    ingress(conn, :callback)
  end

  post "/.mesh/interstitial/confirm" do
    ingress(conn, :interstitial)
  end

  post "/.mesh/wake/confirm" do
    ingress(conn, :wake)
  end

  get "/.mesh/launch" do
    ingress(conn, :launch_form)
  end

  post "/.mesh/launch" do
    ingress(conn, :launch)
  end

  get "/.mesh/launch/status" do
    ingress(conn, :launch_status)
  end

  # The public listener answers 404 for these three paths. See Mesh.Ingress.EnvoyBootstrap.
  post "/.mesh/meter/charge-token" do
    meter(conn, :session_mesh_meter_charge_tokens_total, &Mint.authorize/2, &charge_token/3)
  end

  post "/.mesh/meter/admit" do
    meter(
      conn,
      :session_mesh_meter_admissions_total,
      &Mint.authorize_metering/2,
      &Service.admit/3
    )
  end

  post "/.mesh/meter/settle" do
    meter(
      conn,
      :session_mesh_meter_settlements_total,
      &Mint.authorize_metering/2,
      &Service.settle/3
    )
  end

  match "/.mesh/ext_authz" do
    ingress(conn, :authz)
  end

  match "/.mesh/ext_authz/*rest" do
    ingress(conn, :authz)
  end

  match "/.mesh/*rest" do
    send_resp(conn, 404, "")
  end

  match _ do
    ingress(conn, :proxy)
  end

  defp sandbox_host?(conn) do
    opts = conn.private.mesh
    domain = opts[:config].wedges.ingress.sandbox_domain
    match?({:ok, _}, Hostname.parse_host(conn.host, domain, Hostname.hostname_opts(opts)))
  end

  defp named_route(conn, name, action),
    do: route_api(conn, :named_routes, &action.(&1, name, &2, &3))

  defp route_api(conn, feature, action) do
    opts = conn.private.mesh
    settings = opts[:config].wedges.ingress

    cond do
      # On a sandbox host this path belongs to the application behind it.
      sandbox_host?(conn) ->
        ingress(conn, :proxy)

      not (settings.enabled and Map.fetch!(settings, feature).enabled) ->
        json(conn, {404, %{error: :not_found}})

      true ->
        opts =
          Keyword.merge(opts,
            route_sync: opts[:route_sync] || RouteSync,
            route_table: opts[:route_table] || :mesh_route_sync
          )

        with {:ok, token} <- credential(conn),
             {:ok, principal} <- Runtime.verify_caller(token, opts) do
          {conn, response} = action.(conn, principal, opts)
          json(conn, response)
        else
          {:error, :unavailable} -> json(conn, {503, %{error: :unavailable}})
          _ -> json(conn, {401, %{error: :unauthorized}})
        end
    end
  catch
    :exit, _ -> json(conn, {503, %{error: :unavailable}})
  end

  defp ensure_app(conn, caller, opts) do
    with {:ok, body, conn} <- read_body(conn, length: 65_536),
         {:ok, params} <- Jason.decode(body),
         {:ok, request} <- AppRoutes.parse(params) do
      response =
        case AppRoutes.ensure(caller, request, opts) do
          {:ok, route} ->
            {200,
             %{
               route_id: route.route_id,
               hostname: route.hostname,
               actor_uid: route.owner_actor_uid,
               owner_zone: route.owner_zone
             }}

          error ->
            route_error(error)
        end

      {conn, response}
    else
      {:more, _, conn} -> {conn, {413, %{error: :request_too_large}}}
      _ -> {conn, {400, %{error: :invalid_request}}}
    end
  end

  defp remove_app(conn, id, caller, opts) do
    case AppRoutes.remove(caller, id, opts) do
      :ok -> {conn, {200, %{removed: true}}}
      error -> {conn, route_error(error)}
    end
  end

  defp put_named(conn, name, admin, opts) do
    with {:ok, body, conn} <- read_body(conn, length: 65_536),
         {:ok, %{"tenant" => tenant} = params} when is_binary(tenant) <- Jason.decode(body) do
      response =
        with true <- Policy.tenant_admin?(admin, tenant, opts),
             :ok <- check_alias(name, opts),
             {:ok, grant} <- named_grant(name, params),
             {:ok, zone} <- owner_zone(tenant, grant.owner_actor_uid, params, opts),
             # Only Mesh.Ingress.AppRoutes gives a managed app its audience.
             :ok <- if(AppRoutes.managed_zone?(zone, opts), do: {:error, :managed_zone}, else: :ok),
             grant = Map.put(grant, :owner_zone, zone),
             rebind = Map.get(params, "rebind", false),
             operation = if(rebind, do: "rebind", else: "bind"),
             :ok <- audit_alias(operation, tenant, name, grant.owner_actor_uid, admin, opts),
             {:ok, route} <- write_named(rebind, grant, opts) do
          {200,
           %{
             alias: route.route_id,
             tenant: route.tenant_id,
             hostname: route.hostname,
             owner_actor_uid: route.owner_actor_uid,
             owner_zone: route.owner_zone,
             endpoint: route.endpoint_name,
             route_epoch: route.route_epoch,
             rebind_generation: route.rebind_generation
           }}
        else
          error -> route_error(error)
        end

      {conn, response}
    else
      {:more, _, conn} -> {conn, {413, %{error: :request_too_large}}}
      _ -> {conn, {400, %{error: :invalid_request}}}
    end
  end

  defp delete_named(conn, name, admin, opts) do
    conn = fetch_query_params(conn)

    response =
      with {:tenant, tenant} when is_binary(tenant) <- {:tenant, conn.query_params["tenant"]},
           true <- Policy.tenant_admin?(admin, tenant, opts),
           :ok <- check_alias(name, opts),
           :ok <- audit_alias("remove", tenant, name, nil, admin, opts),
           {:ok, %{tenant_id: ^tenant} = route} <- RouteSync.named_route(name, opts),
           # A rebind by another admin can win the race with this removal.
           expected = [
             expected_owner_uid: route.owner_actor_uid,
             expected_rebind_generation: route.rebind_generation,
             route_kind: :named
           ],
           {:ok, _} <- RouteSync.revoke_route(tenant, name, expected ++ opts),
           {:error, :not_found} <- RouteSync.named_route(name, opts) do
        {200, %{removed: true}}
      else
        {:tenant, _} -> {400, %{error: :invalid_request}}
        # The alias of another tenant does not exist for this admin.
        {:ok, _} -> {404, %{error: :not_found}}
        error -> route_error(error)
      end

    {conn, response}
  end

  defp write_named(true, grant, opts), do: RouteSync.rebind_named_route(grant, opts)
  defp write_named(false, grant, opts), do: RouteSync.put_named_route(grant, opts)

  defp check_alias(name, opts) do
    reserved = Hostname.reserved_aliases(opts[:config].wedges.ingress)
    if Hostname.valid_alias?(name, reserved), do: :ok, else: {:error, :invalid_alias}
  end

  # The audit log keeps only identifiers of this form. Refuse an owner that it
  # could not name.
  defp named_grant(name, params) do
    uid = params["owner_actor_uid"]
    audience = for key <- ~w(allow_principals allow_groups allow_zones), do: params[key]

    if Map.keys(params) -- @named_fields == [] and
         matches?(uid, ~r/\A[A-Za-z0-9_-]{1,256}\z/) and
         (not is_map_key(params, "owner_zone") or zone?(params["owner_zone"])) and
         (not is_map_key(params, "source_route_id") or
            matches?(params["source_route_id"], ~r/\A[a-z0-9-]{1,63}\z/)) and
         matches?(params["endpoint"], ~r/\A[A-Za-z0-9_.-]+\z/) and
         (is_nil(params["activation_id"]) or matches?(params["activation_id"], ~r/\A[^\s]{1,256}\z/)) and
         is_boolean(Map.get(params, "rebind", false)) and Enum.all?(audience, &audience?/1) do
      {:ok,
       %{
         route_id: name,
         tenant_id: params["tenant"],
         owner_actor_uid: uid,
         activation_id: params["activation_id"],
         endpoint_name: params["endpoint"],
         allow_principals: params["allow_principals"],
         allow_groups: params["allow_groups"],
         allow_zones: params["allow_zones"]
       }}
    else
      {:error, :invalid_request}
    end
  end

  # The policy decides on the zone of the owner, so a caller must not choose it.
  # Take it from a source that authenticated the actor: its live session, or the
  # runtime. A zone in the request only states what the caller expects.
  defp owner_zone(tenant, uid, params, opts) do
    with {:ok, zone} <- verified_zone(tenant, uid, params["source_route_id"], opts) do
      if Map.get(params, "owner_zone", zone) == zone,
        do: {:ok, zone},
        else: {:error, :owner_zone_mismatch}
    end
  end

  defp verified_zone(tenant, uid, source, opts) do
    with {:ok, pid} <- SessionSup.lookup({:actor_uid, tenant, uid}, opts),
         {:ok, %{principal: principal}} <- Session.info(pid),
         # Without a runtime binding, the UID is only the name of a caller.
         %{tenant_id: ^tenant, runtime_binding: %{actor_uid: ^uid}, zone: zone} <- principal,
         true <- not Principal.expired?(principal) and zone?(zone) do
      {:ok, zone}
    else
      _ -> runtime_zone(tenant, uid, source || String.replace(uid, "-", ""), opts)
    end
  end

  defp runtime_zone(tenant, uid, route_id, opts) do
    {adapter, runtime_opts} = Runtime.adapter(opts)

    with {:ok, %{tenant_id: ^tenant, actor_uid: ^uid, zone: zone} = found} <-
           adapter.lookup_route(tenant, route_id, runtime_opts),
         true <- Map.get(found, :route_id, route_id) == route_id and zone?(zone) do
      {:ok, zone}
    else
      {:error, :unavailable} = error -> error
      _ -> {:error, :owner_zone_unverified}
    end
  end

  defp zone?(value), do: matches?(value, ~r/\A[^\s]{1,256}\z/)

  defp matches?(value, pattern), do: is_binary(value) and Regex.match?(pattern, value)

  defp audience?(nil), do: true

  defp audience?(list),
    do: is_list(list) and Enum.all?(list, &(is_binary(&1) and String.trim(&1) != ""))

  # MESH-12: without an audit record there is no change. The log drops an
  # identifier that could be a credential, and a record must name the tenant and
  # the admin.
  defp audit_alias(operation, tenant, name, owner, admin, opts) do
    if Enum.all?([tenant, admin.actor_id], &matches?(&1, ~r/\A[A-Za-z0-9_-]{1,256}\z/)) do
      Audit.record(
        :admin,
        %{
          tenant_id: tenant,
          actor_id: admin.actor_id,
          route_id: name,
          target_id: owner,
          operation: operation
        },
        server: opts[:audit_server] || Audit,
        metrics_table: opts[:metrics_table]
      )
    else
      {:error, :unauditable_identity}
    end
  end

  defp route_error(false), do: {403, %{error: :forbidden}}
  defp route_error({:error, :forbidden}), do: {403, %{error: :forbidden}}
  defp route_error({:error, :overloaded}), do: {429, %{error: :overloaded}}

  defp route_error({:error, reason}) when reason in [:invalid_request, :invalid_alias],
    do: {400, %{error: reason}}

  defp route_error({:error, reason}) when reason in [:invalid_route, :invalid_host],
    do: {400, %{error: :invalid_request}}

  defp route_error({:error, reason})
       when reason in [:route_id_reused, :stale_route_epoch, :revoked],
       do: {409, %{error: reason}}

  defp route_error({:error, reason})
       when reason in [:managed_zone, :owner_zone_mismatch, :unauditable_identity],
       do: {403, %{error: reason}}

  defp route_error({:error, :owner_zone_unverified}), do: {422, %{error: :owner_zone_unverified}}

  defp route_error({:error, :shared_store_required}),
    do: {503, %{error: :shared_store_required}}

  defp route_error({:error, :not_found}), do: {404, %{error: :not_found}}
  defp route_error({:error, :audit_unavailable}), do: {503, %{error: :audit_unavailable}}
  defp route_error(_), do: {503, %{error: :unavailable}}

  # Each meter endpoint serves only the services of the listed zones.
  defp meter(conn, metric, authorize, action) do
    opts = conn.private.mesh

    if opts[:config].extensions.meter.enabled do
      {conn, result, response} = meter_reply(conn, authorize, action, opts)
      Metrics.inc(metric, %{result: result}, 1, metrics_table: opts[:metrics_table])
      conn |> put_resp_header("cache-control", "no-store") |> json(response)
    else
      send_resp(conn, 404, "")
    end
  end

  defp meter_reply(conn, authorize, action, opts) do
    with {:ok, credential} <- service_credential(conn),
         {:ok, principal} <- Runtime.verify_caller(credential, opts),
         :ok <- authorize.(principal, opts),
         {:ok, body, conn} <- read_body(conn, length: 65_536),
         {:ok, request} <- Jason.decode(body) do
      {result, response} = action.(principal, request, opts)
      {conn, result, response}
    else
      {:more, _, conn} -> {conn, :error, {413, %{error: :request_too_large}}}
      {:error, :unauthorized} -> {conn, :denied, {401, %{error: :unauthorized}}}
      {:error, :forbidden} -> {conn, :denied, {403, %{error: :forbidden}}}
      {:error, :unavailable} -> {conn, :unavailable, {503, %{error: :unavailable}}}
      {:error, reason} when is_atom(reason) -> {conn, :error, {400, %{error: reason}}}
      _ -> {conn, :error, {400, %{error: :invalid_request}}}
    end
  end

  defp charge_token(principal, request, opts) do
    case Mint.mint(principal, request, opts) do
      {:ok, issued} ->
        {:ok, {200, issued}}

      {:error, reason} when reason in [:unavailable, :keys_unavailable] ->
        {:unavailable, {503, %{error: reason}}}

      {:error, reason} ->
        {:error, {400, %{error: reason}}}
    end
  end

  defp mcp_json(conn, {status, _} = response, request \\ nil) do
    tool =
      case request do
        %{"method" => "tools/call", "params" => %{"name" => name}} -> name
        %{"method" => method} -> method
        _ -> :unknown
      end

    Metrics.request(:mcp, tool, status, conn.private.mesh)
    json(conn, response)
  end

  defp ingress(conn, action) when action in [:authz, :proxy] do
    mode = if action == :authz, do: :ext_authz, else: :proxy

    conn
    |> register_before_send(fn conn ->
      Metrics.request(:ingress, mode, conn.status, conn.private.mesh)
      conn
    end)
    |> serve_ingress(action)
  end

  defp ingress(conn, action), do: serve_ingress(conn, action)

  defp serve_ingress(conn, action) do
    conn = %{conn | req_headers: Headers.fill_empty(conn.req_headers)}
    opts = conn.private.mesh
    settings = opts[:config].wedges.ingress

    if settings.enabled do
      opts =
        Keyword.merge(opts,
          sandbox_domain: settings.sandbox_domain,
          mesh_issuer: settings.mesh_issuer,
          route_sync: opts[:route_sync] || RouteSync,
          route_table: opts[:route_table] || :mesh_route_sync
        )

      opts =
        Keyword.put_new(opts, :runtime_fallback, opts[:config].adapters.runtime.transport == :grpc)

      dispatch_ingress(conn, action, opts)
    else
      json(conn, MCP.error(nil, :not_found))
    end
  catch
    :exit, {:noproc, _} -> send_resp(conn, 503, "unavailable")
    :exit, {:timeout, _} -> send_resp(conn, 503, "unavailable")
  end

  defp dispatch_ingress(conn, :authz, opts) do
    path = String.replace_prefix(conn.request_path, "/.mesh/ext_authz", "")
    request = request(conn, if(path == "", do: "/", else: path), opts)

    request = %{request | remote_ip: envoy_peer(conn, opts)}

    case ExtAuthz.check(request, opts) do
      {:allow, decision} ->
        case grant(request, decision, opts) do
          {:ok, headers} -> conn |> merge_resp_headers(headers) |> send_resp(200, "")
          refused -> refuse_grant(conn, refused)
        end

      # HTTP ext_authz treats a 200 challenge as an allow and discards
      # its body. Forward a single-use response, never an upstream grant.
      {:deny, %{status: 200} = denial} ->
        case challenge(conn, request, denial, opts) do
          %Plug.Conn{} = conn -> conn
          refused -> refuse_grant(conn, refused)
        end

      {:deny, denial} ->
        deny(conn, denial)
    end
  end

  defp dispatch_ingress(conn, :proxy, opts) do
    request = request(conn, conn.request_path, opts)
    apex = ExtAuthz.apex(request, opts)

    cond do
      opts[:config].wedges.ingress.local_dev_only && !opts[:proxy_only] ->
        case ExtAuthz.check(request, opts) do
          {:allow, decision} -> StreamProxy.proxy_conn(conn, decision, opts)
          {:deny, denial} -> deny(conn, denial)
        end

      # Envoy answers the apex through ext_authz. This is for a direct request.
      apex != :ok ->
        {:respond, status, headers, body} = apex
        deny(conn, %{status: status, headers: headers, body: body})

      true ->
        case StreamProxy.take_grant(conn, opts) do
          {:ok, decision} -> StreamProxy.proxy_conn(conn, decision, opts)
          {:deny, denial} -> deny(conn, denial)
          :error -> send_resp(conn, 403, "forbidden")
        end
    end
  end

  defp dispatch_ingress(conn, :oauth_callback, opts) do
    conn = fetch_query_params(conn)

    with true <- conn.host == opts[:config].wedges.ingress.auth_host,
         %{"code" => code, "state" => state} <- conn.query_params,
         {:ok, tx} <- Browser.extract_oauth_tx(conn.req_headers),
         {:ok, handoff} <- Login.complete_oauth(state, code, [browser_binding: tx] ++ opts) do
      if handoff.route_id == Launcher.auth_route(),
        do: launch_session(conn, handoff, opts),
        else: route_handoff(conn, handoff, opts)
    else
      _ -> send_resp(conn, 401, "")
    end
  end

  defp dispatch_ingress(conn, action, opts)
       when action in [:launch_form, :launch, :launch_status] do
    if Launcher.enabled?(opts) and conn.host == opts[:config].wedges.ingress.auth_host,
      do: launcher(conn, action, opts),
      else: send_resp(conn, 404, "")
  end

  defp dispatch_ingress(conn, action, opts) do
    # Bind the code and all confirmations to the exact route host. Never
    # accept a principal, redirect host or route selector from query params.
    with {:ok, host} <-
           Hostname.parse_host(conn.host, opts[:sandbox_domain], Hostname.hostname_opts(opts)) do
      browser(fetch_query_params(conn), action, host, opts)
    else
      _ -> send_resp(conn, 404, "")
    end
  end

  # The response headers that make Envoy let the request through. With the
  # opt-in module, a signed grant replaces the one that StreamProxy keeps.
  defp grant(request, decision, opts) do
    if EnvoyControl.enabled?(opts) do
      with {:ok, grant} <- EnvoyControl.mint_grant(request, decision, opts) do
        # The module sets the response headers itself. No proxy after Envoy
        # removes the credentials of the caller, so Envoy must.
        set = List.keydelete(decision.set_headers, "cookie", 0)
        {:ok, [{"x-mesh-envoy-grant", grant} | remove(decision)] ++ set}
      end
    else
      with :ok <- StreamProxy.grant(request, decision, opts),
           do: {:ok, decision.set_headers ++ decision.response_headers}
    end
  end

  # Envoy removes these after it sets the others. The module strips the mesh
  # cookies, because ext_authz can join several Cookie fields into one text.
  defp remove(%{remove_headers: names, set_headers: set}) do
    case Enum.reject(names, &(&1 == "cookie" or List.keymember?(set, &1, 0))) do
      [] -> []
      names -> [{"x-envoy-auth-headers-to-remove", Enum.join(names, ",")}]
    end
  end

  defp challenge(conn, request, denial, opts) do
    if EnvoyControl.enabled?(opts) do
      with {:ok, grant} <- EnvoyControl.mint_challenge(request, denial, opts),
           do: conn |> put_resp_header("x-mesh-envoy-grant", grant) |> send_resp(200, "")
    else
      with {:ok, handle} <- StreamProxy.challenge(request, denial, opts),
           do: conn |> put_resp_header("x-mesh-charge-handle", handle) |> deny(denial)
    end
  end

  defp refuse_grant(conn, :expired), do: send_resp(conn, 503, "lease expired")
  defp refuse_grant(conn, :revoked), do: send_resp(conn, 404, "not found")
  defp refuse_grant(conn, :invalid), do: send_resp(conn, 400, "bad request")

  defp route_handoff(conn, handoff, opts) do
    lookup = Keyword.merge(opts, tenant_id: handoff.tenant_id, shard: handoff.shard)

    with {:ok, route} <- RouteSync.lookup_route(handoff.route_id, lookup),
         true <- route.tenant_id == handoff.tenant_id do
      see_other(conn, "https://#{route.hostname}/.mesh/callback?code=#{handoff.code}")
    else
      _ -> send_resp(conn, 401, "")
    end
  end

  # The callback is already on the auth host, so its session needs no second
  # redirect to set the cookie.
  defp launch_session(conn, handoff, opts) do
    with true <- Launcher.enabled?(opts),
         {:ok, session} <-
           Login.exchange_handoff_code(handoff.code, Launcher.auth_route(), opts) do
      conn
      |> prepend_resp_headers([
        {"set-cookie", session.set_cookie},
        {"set-cookie", Browser.clear_oauth_tx_cookie()}
      ])
      |> see_other("/.mesh/launch")
    else
      _ -> send_resp(conn, 401, "")
    end
  end

  defp launcher(conn, :launch_form, opts) do
    case launch_principal(conn, opts) do
      {:ok, principal} ->
        case Launcher.zones(principal, opts) do
          [] -> launch_error(conn, 403, "Not allowed", "Your account cannot start an app.")
          zones -> launch_page(conn, 200, LaunchPage.form(zones))
        end

      {:error, :forbidden} ->
        launch_error(conn, 403, "Not allowed", "Your account cannot start an app.")

      :error ->
        # The callback must come from this browser. Otherwise a link to a
        # callback could sign another user in to this account.
        tx = Base.url_encode64(:crypto.strong_rand_bytes(32), padding: false)
        bound = [browser_binding: tx] ++ opts
        {:ok, oauth} = Login.start_oauth(Launcher.auth_route(), "/.mesh/launch", bound)

        conn
        |> put_resp_header("set-cookie", Browser.oauth_tx_cookie(tx))
        |> redirect(302, oauth.redirect_url)
    end
  end

  defp launcher(conn, :launch, opts) do
    with :ok <- same_origin(conn, opts),
         {:ok, principal} <- launch_principal(conn, opts),
         {:admit, true} <- {:admit, WakeGate.admit?(envoy_peer(conn, opts), opts)} do
      case launch_params(conn) do
        {:ok, form, conn} -> launch(conn, principal, form, opts)
        {:more, _, conn} -> launch_error(conn, 413, "Request too large", "The form has too much data.")
        {:error, _} -> launch_error(conn, 400, "Invalid request", "The form is not valid.")
      end
    else
      {:error, :invalid_origin} ->
        launch_error(conn, 403, "Not allowed", "Start the app from the launcher page.")

      {:error, :forbidden} ->
        launch_error(conn, 403, "Not allowed", "Your account cannot start an app.")

      :error ->
        launch_signed_out(conn)

      {:admit, false} ->
        launch_busy(conn)
    end
  end

  defp launcher(conn, :launch_status, opts) do
    conn = fetch_query_params(conn)

    with {:ok, principal} <- launch_principal(conn, opts),
         {:ok, launch} <- Launcher.status(conn.query_params["id"], principal, opts) do
      case launch.status do
        :pending ->
          conn
          |> put_resp_header("refresh", "2")
          |> launch_page(202, LaunchPage.starting(launch.name))

        {:ok, app} ->
          open_app(conn, principal, launch.zone, app, opts)

        {:error, _} ->
          launch_failed(conn)
      end
    else
      :error ->
        launch_signed_out(conn)

      {:error, :forbidden} ->
        launch_error(conn, 403, "Not allowed", "Your account cannot open this app.")

      _ ->
        launch_error(conn, 404, "Not found", "This launch does not exist or it expired.")
    end
  end

  defp launch(conn, principal, form, opts) do
    zone = form["zone"]
    name = form["name"]

    cond do
      zone not in Launcher.zones(principal, opts) ->
        launch_error(conn, 403, "Not allowed", "Your account cannot start an app in this zone.")

      not Launcher.valid_name?(name) ->
        message =
          "Use 1 to 48 lowercase letters, digits and hyphens. " <>
            "Start and end with a letter or digit."

        launch_error(conn, 400, "Invalid name", message)

      true ->
        with :ok <- Launcher.check_capacity(principal, opts),
             {:admit, true} <- {:admit, WakeGate.admit_wake?(opts)} do
          start_app(conn, principal, zone, name, opts)
        else
          {:error, :unavailable} -> launch_failed(conn)
          _ -> launch_busy(conn)
        end
    end
  end

  defp start_app(conn, principal, zone, name, opts) do
    Audit.record(
      :launch,
      %{tenant_id: principal.tenant_id, actor_id: principal.actor_id, zone: zone, name: name},
      server: opts[:audit_server] || Audit,
      metrics_table: opts[:metrics_table]
    )

    case Launcher.launch(principal, zone, name, Launcher.wait_ms(opts), opts) do
      {:ok, app} -> open_app(conn, principal, zone, app, opts)
      {:pending, token} -> see_other(conn, "/.mesh/launch/status?id=#{token}")
      {:error, :overloaded} -> launch_busy(conn)
      {:error, _} -> launch_failed(conn)
    end
  end

  defp open_app(conn, principal, zone, app, opts) do
    case Launcher.authorize_app(principal, zone, app, opts) do
      :ok ->
        see_other(conn, app_url(conn, app.host, opts))

      {:error, :forbidden} ->
        launch_error(conn, 403, "Not allowed", "Your account cannot open this app.")

      {:error, :unavailable} ->
        launch_failed(conn)
    end
  end

  # A deny of a principal or a tenant applies to each route ID, so also here.
  defp launch_principal(conn, opts) do
    with {:ok, {"__Host-mesh-session", token}} <- Browser.extract_mesh_cookie(conn.req_headers),
         {:ok, principal} <- Login.verify_cookie(token, Launcher.auth_route(), opts) do
      actor = Mesh.Principal.actor_uid(principal)

      if RouteSync.revoked?(principal.tenant_id, Launcher.auth_route(), actor, opts),
        do: {:error, :forbidden},
        else: {:ok, principal}
    else
      _ -> :error
    end
  end

  defp same_origin(conn, opts) do
    request = request(conn, conn.request_path, opts)
    site = Headers.values(conn.req_headers, "sec-fetch-site")

    if Enum.all?(site, &(&1 == "same-origin")) do
      Browser.check_origin(
        conn.method,
        conn.req_headers,
        request.scheme,
        conn.host,
        request.port
      )
    else
      {:error, :invalid_origin}
    end
  end

  # Answer with the conn that read_body returns. An older one makes the server
  # wait for the body again.
  defp launch_params(conn) do
    with [type] <- get_req_header(conn, "content-type"),
         {:ok, "application", "x-www-form-urlencoded", _} <- Plug.Conn.Utils.content_type(type),
         {:ok, body, conn} <- read_body(conn, length: 4_096) do
      {:ok, decode_form(body), conn}
    else
      {:more, _, _} = more -> more
      _ -> {:error, :invalid_request}
    end
  end

  # Without its fields, a malformed form names no zone.
  defp decode_form(body) do
    Plug.Conn.Query.decode(body)
  rescue
    Plug.Conn.InvalidQueryError -> %{}
  end

  # Redirect through /.mesh/login so a user without a host-scoped cookie on the
  # newly launched app signs in via OIDC instead of landing on a 401.
  defp app_url(conn, host, opts) do
    if opts[:config].wedges.ingress.local_dev_only,
      do: "#{conn.scheme}://#{host}/.mesh/login",
      else: "https://#{host}/.mesh/login"
  end

  defp launch_busy(conn),
    do: launch_error(conn, 429, "Too many requests", "Wait a moment and try again.")

  defp launch_failed(conn),
    do: launch_error(conn, 503, "The app did not start", "Try again in a moment.")

  defp launch_signed_out(conn),
    do: launch_error(conn, 401, "Signed out", "Go back to the launcher to sign in again.")

  defp launch_error(conn, status, title, message),
    do: launch_page(conn, status, LaunchPage.error(title, message))

  # The CSP has no form-action, because a browser would apply it to the redirect
  # from the form to the app. With no-referrer the browser would send the form
  # with "Origin: null", which same_origin/2 refuses.
  defp launch_page(conn, status, html) do
    conn
    |> merge_resp_headers([
      {"content-type", "text/html; charset=utf-8"},
      {"content-security-policy",
       "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'"},
      {"x-robots-tag", "noindex"},
      {"cache-control", "no-store"},
      {"referrer-policy", "same-origin"}
    ])
    |> send_resp(status, html)
  end

  defp see_other(conn, location), do: redirect(conn, 303, location)

  defp redirect(conn, status, location) do
    conn
    |> put_resp_header("location", location)
    |> put_resp_header("cache-control", "no-store")
    |> put_resp_header("referrer-policy", "no-referrer")
    |> send_resp(status, "")
  end

  defp browser(conn, :login, route, opts) do
    {:ok, oauth} = Login.start_oauth(route.route_id, "/", opts)
    conn |> put_resp_header("location", oauth.redirect_url) |> send_resp(302, "")
  end

  defp browser(conn, :callback, host, opts) do
    with code when is_binary(code) <- conn.query_params["code"],
         {:ok, session} <- Login.exchange_handoff_code(code, host.route_id, opts),
         {:ok, route} <- browser_route(host, session.principal, opts),
         true <- route.hostname == host.host,
         true <- session.principal.tenant_id == route.tenant_id,
         # An alias can move between the sign-in and this request.
         true <- session.owner_binding == RouteSync.owner_binding(route) do
      conn
      |> put_resp_header("set-cookie", session.set_cookie)
      |> see_other("/")
    else
      _ -> send_resp(conn, 401, "")
    end
  end

  defp browser(conn, action, host, opts) do
    request = request(conn, conn.request_path, opts)

    with :ok <-
           Browser.check_origin(
             conn.method,
             conn.req_headers,
             request.scheme,
             conn.host,
             request.port
           ),
         {:ok, {"__Host-mesh-session", token}} <- Browser.extract_mesh_cookie(conn.req_headers),
         {:ok, principal, binding} <- Login.verify_bound_cookie(token, host.route_id, opts),
         {:ok, route} <- browser_route(host, principal, opts),
         true <- binding == RouteSync.owner_binding(route),
         true <- route.hostname == host.host,
         true <- principal.tenant_id == route.tenant_id,
         false <-
           RouteSync.revoked?(
             route.tenant_id,
             route.route_id,
             Mesh.Principal.actor_uid(principal),
             opts
           ) do
      case action do
        :wake -> Login.confirm_wake_click(RouteSync.binding_id(route), principal.actor_id, opts)
        :interstitial -> Login.confirm_interstitial(RouteSync.binding_id(route), principal.actor_id, opts)
      end

      conn |> put_resp_header("location", "/") |> send_resp(303, "")
    else
      _ -> send_resp(conn, 403, "")
    end
  end

  defp browser_route(host, principal, opts) do
    # Only the trusted configured shard may claim a runtime-derived host.
    lookup = Keyword.merge(opts, tenant_id: principal.tenant_id, shard: opts[:shard] || "a")
    RouteSync.lookup_route(host.route_id, lookup)
  end

  # Only the loopback ext_authz transport carries Envoy's canonical peer IP.
  defp envoy_peer(%{remote_ip: {127, 0, 0, 1}} = conn, opts) do
    with false <- opts[:config].wedges.ingress.local_dev_only,
         [address] <- get_req_header(conn, "x-envoy-external-address"),
         {:ok, ip} <- :inet.parse_strict_address(:binary.bin_to_list(address)) do
      ip
    else
      _ -> conn.remote_ip
    end
  end

  defp envoy_peer(conn, _), do: conn.remote_ip

  defp request(conn, path, opts) do
    # Only loopback development permits plaintext external origins. Never
    # trust forwarding headers supplied by callers to select a scheme.
    scheme = if opts[:config].wedges.ingress.local_dev_only, do: conn.scheme, else: :https

    port =
      case get_req_header(conn, "host") do
        [authority] -> URI.parse("#{scheme}://#{authority}").port
        _ -> conn.port
      end

    %{
      method: conn.method,
      path: path,
      host: conn.host,
      port: port,
      scheme: scheme,
      headers: conn.req_headers,
      remote_ip: conn.remote_ip
    }
  end

  defp deny(conn, denial),
    do: conn |> merge_resp_headers(denial.headers) |> send_resp(denial.status, denial.body)

  # No JWT belongs in the application Authorization header on this control endpoint.
  defp credential(conn) do
    with false <-
           Enum.any?(
             get_req_header(conn, "authorization"),
             &Regex.match?(~r/^Bearer\s+[^.\s]+\.[^.\s]+\.[^.\s]*$/i, &1)
           ),
         ["Bearer " <> token] <- get_req_header(conn, "x-mesh-authorization"),
         true <- Regex.match?(~r/^[^\s,]+$/, token) do
      {:ok, token}
    else
      _ -> {:error, :unauthorized}
    end
  end

  # A service has no application credential to confuse with its own. Accept one
  # header only, so the caller cannot present two identities.
  defp service_credential(conn) do
    token =
      case {get_req_header(conn, "authorization"), get_req_header(conn, "x-mesh-authorization")} do
        {["Bearer " <> token], []} -> token
        {[], ["Bearer " <> token]} -> token
        {[], [token]} -> token
        _ -> ""
      end

    if Regex.match?(~r/\A[^\s,]+\z/, token), do: {:ok, token}, else: {:error, :unauthorized}
  end

  defp json(conn, {status, nil}), do: send_resp(conn, status, "")

  defp json(conn, {status, body}),
    do:
      conn |> put_resp_content_type("application/json") |> send_resp(status, Jason.encode!(body))
end
