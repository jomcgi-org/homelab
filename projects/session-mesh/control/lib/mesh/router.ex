defmodule Mesh.Router do
  use Plug.Router
  alias Mesh.{MCP, Metrics, Runtime, RouteSync, StreamProxy, XDS}
  alias Mesh.Ingress.{Browser, ExtAuthz, Hostname, Login}
  alias Mesh.Meter.{Mint, Service}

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
    if draining?(conn.private.mesh),
      do: json(conn, {503, %{status: "draining"}}),
      else: json(conn, {200, %{status: "ok"}})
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

  # The public listener answers 404 for these three paths. See Mesh.XDS.
  post "/.mesh/meter/charge-token" do
    meter(conn, :session_mesh_meter_charge_tokens_total, &charge_token/3)
  end

  post "/.mesh/meter/admit" do
    meter(conn, :session_mesh_meter_admissions_total, &Service.admit/3)
  end

  post "/.mesh/meter/settle" do
    meter(conn, :session_mesh_meter_settlements_total, &Service.settle/3)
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

  post "/v3/:resource" when resource == "discovery:routes" do
    ingress(conn, :rds)
  end

  match _ do
    ingress(conn, :proxy)
  end

  # Each meter endpoint serves only the services of the listed zones.
  defp meter(conn, metric, action) do
    opts = conn.private.mesh

    if opts[:config].extensions.meter.enabled do
      {conn, result, response} = meter_reply(conn, action, opts)
      Metrics.inc(metric, %{result: result}, 1, metrics_table: opts[:metrics_table])
      conn |> put_resp_header("cache-control", "no-store") |> json(response)
    else
      send_resp(conn, 404, "")
    end
  end

  defp meter_reply(conn, action, opts) do
    with {:ok, credential} <- service_credential(conn),
         {:ok, principal} <- Runtime.verify_caller(credential, opts),
         :ok <- Mint.authorize(principal, opts),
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

  defp dispatch_ingress(conn, :rds, opts) do
    # Envoy 1.40 includes its extension catalogue (~77 KiB) in the node metadata.
    with true <- XDS.rds_enabled?(opts),
         {:ok, json, conn} <- read_body(conn, length: 262_144),
         {:ok, request} when is_map(request) <- Jason.decode(json) do
      # The next REST poll reports the version the client accepted.
      :telemetry.execute([:mesh, :rds, :request], %{monotonic_time: System.monotonic_time()}, %{
        version: request["version_info"] || request["versionInfo"],
        xds: opts[:xds]
      })

      case XDS.handle_rds_request(request, opts) do
        {:ok, response} -> json(conn, {200, response})
        :not_modified -> send_resp(conn, 304, "")
      end
    else
      mode when mode in [:ext_authz, false] -> send_resp(conn, 404, "")
      _ -> send_resp(conn, 400, "")
    end
  end

  defp dispatch_ingress(conn, :authz, opts) do
    path = String.replace_prefix(conn.request_path, "/.mesh/ext_authz", "")
    request = request(conn, if(path == "", do: "/", else: path), opts)

    request = %{request | remote_ip: envoy_peer(conn, opts)}

    case ExtAuthz.check(request, opts) do
      {:allow, decision} ->
        case StreamProxy.grant(request, decision, opts) do
          :ok ->
            conn
            |> merge_resp_headers(decision.set_headers ++ decision.response_headers)
            |> send_resp(200, "")

          :expired ->
            send_resp(conn, 503, "lease expired")
        end

      # HTTP ext_authz treats a 200 challenge as an allow and discards
      # its body. Forward a single-use response, never an upstream grant.
      {:deny, %{status: 200} = denial} ->
        case StreamProxy.challenge(request, denial, opts) do
          {:ok, handle} -> conn |> put_resp_header("x-mesh-charge-handle", handle) |> deny(denial)
          :expired -> send_resp(conn, 503, "lease expired")
        end

      {:deny, denial} ->
        deny(conn, denial)
    end
  end

  defp dispatch_ingress(conn, :proxy, opts) do
    cond do
      opts[:config].wedges.ingress.local_dev_only && !opts[:proxy_only] ->
        case ExtAuthz.check(request(conn, conn.request_path, opts), opts) do
          {:allow, decision} -> StreamProxy.proxy_conn(conn, decision, opts)
          {:deny, denial} -> deny(conn, denial)
        end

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
         {:ok, handoff} <- Login.complete_oauth(state, code, opts),
         lookup = Keyword.merge(opts, tenant_id: handoff.tenant_id, shard: handoff.shard),
         {:ok, route} <- RouteSync.lookup_route(handoff.route_id, lookup),
         true <- route.tenant_id == handoff.tenant_id do
      location = "https://#{route.hostname}/.mesh/callback?code=#{handoff.code}"

      conn
      |> put_resp_header("location", location)
      |> put_resp_header("cache-control", "no-store")
      |> put_resp_header("referrer-policy", "no-referrer")
      |> send_resp(303, "")
    else
      _ -> send_resp(conn, 401, "")
    end
  end

  defp dispatch_ingress(conn, action, opts) do
    # Bind the code and all confirmations to the exact route host. Never
    # accept a principal, redirect host or route selector from query params.
    with {:ok, host} <- Hostname.parse_host(conn.host, opts[:sandbox_domain]) do
      browser(fetch_query_params(conn), action, host, opts)
    else
      _ -> send_resp(conn, 404, "")
    end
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
         true <- session.principal.tenant_id == route.tenant_id do
      conn
      |> put_resp_header("set-cookie", session.set_cookie)
      |> put_resp_header("cache-control", "no-store")
      |> put_resp_header("referrer-policy", "no-referrer")
      |> put_resp_header("location", "/")
      |> send_resp(303, "")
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
         {:ok, principal} <- Login.verify_cookie(token, host.route_id, opts),
         {:ok, route} <- browser_route(host, principal, opts),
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
        :wake -> Login.confirm_wake_click(route.route_id, principal.actor_id, opts)
        :interstitial -> Login.confirm_interstitial(route.route_id, principal.actor_id, opts)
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
    do: conn |> prepend_resp_headers(denial.headers) |> send_resp(denial.status, denial.body)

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
