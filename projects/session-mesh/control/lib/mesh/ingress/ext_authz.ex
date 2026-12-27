defmodule Mesh.Ingress.ExtAuthz do
  @moduledoc """
  Fail-closed ingress decision. The caller supplies the external scheme,
  authority and peer address from trusted transport metadata.
  """
  alias Mesh.{Policy, Principal, RouteSync, Runtime}
  alias Mesh.Ingress.{Browser, CallerCache, Headers, Hostname, Launcher, Login, WakeGate}

  @robots {"x-robots-tag", "noindex"}
  @html {"content-type", "text/html; charset=utf-8"}
  @interstitial """
  <p>This sandbox serves untrusted content.</p>
  <form method="post" action="/.mesh/interstitial/confirm"><button>Continue</button></form>
  """

  @spec check(map(), keyword()) ::
          {:allow, map()} | {:deny, %{status: integer(), headers: Headers.t(), body: binary()}}
  def check(request, opts \\ []) do
    ingress = if opts[:config], do: opts[:config].wedges.ingress, else: %{}
    opts = Keyword.put_new(opts, :mesh_issuer, ingress[:mesh_issuer] || "mesh")
    key = opts[:rate_key] || request[:remote_ip] || request[:rate_key] || :unknown

    if WakeGate.admit?(key, opts) do
      with :ok <- apex(request, opts),
           {:ok, principal, credential} <- authenticate(request.headers, opts),
           :ok <- origin(request, credential),
           {:ok, host} <- hostname(request, opts[:sandbox_domain] || ingress[:sandbox_domain], opts),
           :ok <- bind_cookie(host, credential),
           {:ok, authorized} <- authorize(host, principal, credential, opts),
           {:ok, route} <- endpoint(authorized, host, principal, credential, opts),
           :ok <-
             WakeGate.check_handoff(request.method, request[:handed_off] || opts[:handed_off]),
           :ok <- interstitial(request, route, principal, ingress, opts),
           {:ok, current} <- wake(request, route, principal, host, credential, opts),
           {:ok, sanitized} <- Headers.sanitize_request(request.headers, current, principal, opts) do
        response = [@robots, {"content-security-policy", Browser.iframe_csp(current)}]

        {:allow,
         Map.merge(sanitized, %{route: current, principal: principal, response_headers: response})}
      else
        {:respond, status, headers, body} ->
          # Gateway consent pages must never be framed, even by an approved embedder.
          headers =
            if @html in headers,
              do: [{"content-security-policy", "frame-ancestors 'none'"} | headers],
              else: headers

          deny(status, body, headers)

        {:error, :invalid_origin} ->
          deny(403, "forbidden")

        {:error, :forbidden} ->
          deny(403, "forbidden")

        {:error, :not_found} ->
          deny(404, "not found")

        {:error, :unauthenticated} ->
          if browser_login_redirect?(request) do
            deny(302, "", [
              {"location", "/.mesh/login"},
              {"cache-control", "no-store"},
              {"referrer-policy", "no-referrer"},
              @robots
            ])
          else
            deny(401, "unauthorized")
          end

        {:error, _} ->
          deny(401, "unauthorized")
      end
    else
      deny(429, "overloaded")
    end
  rescue
    _ -> deny(503, "unavailable")
  catch
    :exit, _ -> deny(503, "unavailable")
  end

  @doc """
  Send a browser that opens the bare sandbox domain to the launcher. The answer
  depends only on the request line and the configuration, and it sets no cookie.
  Any other request gets `:ok` and takes the normal path.
  """
  @spec apex(map(), keyword()) :: :ok | {:respond, 302, Headers.t(), binary()}
  def apex(%{method: method} = request, opts) when method in ["GET", "HEAD"] do
    with true <- request[:path] in [nil, "", "/"],
         %{wedges: %{ingress: ingress}} <- opts[:config],
         true <- Launcher.enabled?(opts),
         true <- apex_host?(request[:host], opts[:sandbox_domain] || ingress.sandbox_domain) do
      {:respond, 302,
       [
         {"location", "https://#{ingress.auth_host}/.mesh/launch"},
         {"cache-control", "no-store"},
         {"referrer-policy", "no-referrer"},
         @robots
       ], ""}
    else
      _ -> :ok
    end
  end

  def apex(_, _), do: :ok

  defp apex_host?(host, domain) when is_binary(host) and is_binary(domain) do
    name = host |> String.downcase(:ascii) |> String.replace(~r/:[0-9]{1,5}\z/, "")
    name == String.downcase(domain, :ascii)
  end

  defp apex_host?(_, _), do: false

  defp deny(status, body, headers \\ [@robots]),
    do: {:deny, %{status: status, headers: headers, body: body}}

  defp authenticate(headers, opts) do
    with false <- Headers.reject_mesh_issuer_auth?(headers, opts),
         {:ok, cookie} <- Browser.extract_mesh_cookie(headers, allow_iframe_embed: true) do
      case Headers.values(headers, "x-mesh-authorization") do
        [] ->
          authenticate_cookie(cookie, opts)

        [bearer] ->
          with [token] <-
                 Regex.run(~r/\ABearer[ \t]+([^\s,]+)\z/i, bearer, capture: :all_but_first),
               {:ok, principal} <- CallerCache.verify(token, opts) do
            {:ok, principal, :bearer}
          else
            _ -> {:error, :unauthorized}
          end

        _ ->
          {:error, :unauthorized}
      end
    else
      _ -> {:error, :unauthorized}
    end
  end

  defp browser_login_redirect?(request) do
    WakeGate.classify(request.method, request.headers) == :browser_nav and
      not String.starts_with?(request[:path] || "/", "/.mesh/") and
      Headers.values(request.headers, "sec-fetch-mode") in [[], ["navigate"]]
  end

  defp authenticate_cookie(nil, _), do: {:error, :unauthenticated}

  defp authenticate_cookie({name, token}, opts) do
    embed = name == "__Host-mesh-embed-session"

    case Login.authenticate_cookie(token, opts) do
      {:ok, principal, %{embed: ^embed} = cookie} -> {:ok, principal, {:cookie, cookie}}
      _ -> {:error, :unauthenticated}
    end
  end

  defp origin(_, :bearer), do: :ok

  defp origin(request, {:cookie, _}) do
    case String.split(request[:host] || "", ":", parts: 2) do
      [host] ->
        Browser.check_origin(
          request.method,
          request.headers,
          request[:scheme],
          host,
          request[:port]
        )

      [host, port] ->
        with {n, ""} <- Integer.parse(port),
             true <- request[:port] in [nil, n] do
          Browser.check_origin(request.method, request.headers, request[:scheme], host, n)
        else
          _ -> {:error, :invalid_origin}
        end
    end
  end

  defp hostname(request, domain, opts) do
    with {:ok, host} <-
           Hostname.parse_host(request[:host], domain, Hostname.hostname_opts(opts)),
         false <- String.starts_with?(request[:path] || "/", "/.mesh/") do
      {:ok, host}
    else
      _ -> {:error, :not_found}
    end
  end

  defp bind_cookie(_, :bearer), do: :ok
  defp bind_cookie(%{route_id: id}, {:cookie, %{route_id: id}}), do: :ok
  defp bind_cookie(_, _), do: {:error, :route_mismatch}

  # An alias can move after the sign-in. Its host is the same then, but the
  # viewer signed in to the application of the previous owner.
  defp current_binding?(_, :bearer), do: true

  defp current_binding?(route, {:cookie, cookie}),
    do: cookie.owner_binding == RouteSync.owner_binding(route)

  defp authorize(host, principal, credential, opts) do
    # Only the configured shard may claim a runtime-derived host.
    lookup = Keyword.merge(opts, tenant_id: principal.tenant_id, shard: opts[:shard] || "a")

    with {:ok, route} <- RouteSync.lookup_route(host.route_id, lookup),
         true <- route.hostname == host.host and (is_nil(host.shard) or route.shard == host.shard),
         true <- principal.tenant_id == route.tenant_id,
         true <- is_binary(route.owner_actor_uid) and route.owner_actor_uid != "",
         false <-
           RouteSync.revoked?(
             route.tenant_id,
             route.route_id,
             Principal.actor_uid(principal),
             opts
           ),
         target = %{tenant_id: route.tenant_id, zone: route.owner_zone},
         :allow <- Policy.authorize(principal, target, :discover, opts) do
      cond do
        not current_binding?(route, credential) ->
          {:error, :unauthenticated}

        match?({:cookie, %{embed: true}}, credential) and not route.allow_iframe_embed ->
          {:error, :unauthorized}

        Policy.authorize(principal, target, :route, opts) != :allow ->
          {:error, :forbidden}

        not audience?(route, principal) ->
          {:error, :forbidden}

        true ->
          {:ok, route}
      end
    else
      _ -> {:error, :not_found}
    end
  end

  # The lookup can change the route and can take long enough for a deny to
  # arrive, so authorize again after it. Without a lookup nothing happened since
  # the first check. Only an authorized caller gets here (MESH-7).
  defp endpoint(route, host, principal, credential, opts) do
    cond do
      RouteSync.endpoint_current?(route, opts) ->
        {:ok, route}

      RouteSync.endpoint_stale_revalidatable?(route, opts) ->
        RouteSync.refresh_endpoint_async(route, opts)
        {:ok, route}

      true ->
        with {:ok, resolved} <- RouteSync.ensure_endpoint(route, opts),
             {:ok, current} <- authorize(host, principal, credential, opts),
             true <- RouteSync.same_grant?(resolved, current) do
          {:ok, current}
        else
          {:error, :unauthenticated} = error -> error
          _ -> {:error, :not_found}
        end
    end
  end

  @doc false
  def audience?(route, principal) do
    (is_nil(route[:allow_principals]) and is_nil(route[:allow_groups]) and
       is_nil(route[:allow_zones])) or
      principal.actor_id in (route[:allow_principals] || []) or
      principal.zone in (route[:allow_zones] || []) or
      Headers.matched_groups(route, principal) != []
  end

  defp interstitial(request, route, principal, ingress, opts) do
    if route.interstitial_enabled and Map.get(ingress, :interstitial_enabled, true) and
         WakeGate.classify(request.method, request.headers) == :browser_nav and
         not Login.interstitial_confirmed?(RouteSync.binding_id(route), principal.actor_id, opts) do
      {:respond, 200, [@html, @robots], @interstitial}
    else
      :ok
    end
  end

  defp wake(_, %{parked: false} = route, _, _, _, _), do: {:ok, route}

  defp wake(request, route, principal, host, credential, opts) do
    bytes = if is_binary(request[:body]), do: byte_size(request.body), else: 0

    opts =
      Keyword.merge(opts,
        body_bytes:
          max(bytes, request[:body_bytes] || opts[:body_bytes] || opts[:parked_bytes] || 0)
      )

    timeout_key = WakeGate.timeout_key(WakeGate.classify(request.method, request.headers))

    callback = fn ->
      # Another request may have finished between authorization and admission.
      case RouteSync.lookup_route(route.route_id, opts) do
        {:ok, %{parked: true} = current} ->
          with true <- RouteSync.same_grant?(current, route),
               {:ok, response} <- runtime_wake(current, timeout_key, opts),
               {:ok, fresh} <- RouteSync.refresh_wake(current, response, opts) do
            {:ok, {response, fresh}}
          end

        {:ok, %{parked: false} = fresh}
        when fresh.route_epoch == route.route_epoch + 1 and
               fresh.owner_actor_uid == route.owner_actor_uid and
               fresh.activation_id != route.activation_id ->
          if RouteSync.http_url?(fresh.upstream_url),
            do: {:ok, {nil, fresh}},
            else: {:error, :stale_route}

        _ ->
          {:error, :stale_route}
      end
    end

    result =
      WakeGate.handle_parked(request.method, request.headers, route, principal, callback, opts)

    # Check the principal again even on failure. A deny may have arrived in flight.
    with {:ok, current} <- authorize(host, principal, credential, opts),
         {:ok, {response, fresh}} <- result,
         {:ok, expected} <- refreshed_route(route, current, fresh, response, opts),
         {:ok, latest} <- authorize(host, principal, credential, opts),
         true <- RouteSync.same_grant?(expected, latest) do
      {:ok, latest}
    else
      false -> {:error, :not_found}
      {:ok, _} -> {:error, :not_found}
      error -> error
    end
  end

  defp runtime_wake(route, timeout_key, opts) do
    if wake = opts[:wake_fn] do
      wake.()
    else
      {adapter, runtime_opts} = Runtime.adapter(opts)
      # Without this, the adapter's default deadline ends a cold wake early.
      limits = if opts[:config], do: opts[:config].limits, else: %{}
      timeout = opts[timeout_key] || limits[timeout_key]

      runtime_opts =
        if timeout, do: Keyword.put_new(runtime_opts, :timeout, timeout), else: runtime_opts

      adapter.wake(route.tenant_id, route.owner_actor_uid, route.activation_id || "", runtime_opts)
    end
  end

  defp refreshed_route(_, current, fresh, _, _) when current.route_id == fresh.route_id do
    if RouteSync.same_grant?(current, fresh), do: {:ok, current}, else: {:error, :not_found}
  end

  # Different route IDs can name different endpoints of the same incarnation.
  defp refreshed_route(route, current, fresh, response, opts)
       when route.route_id != fresh.route_id and is_map(response) do
    if current.parked do
      RouteSync.refresh_wake(route, response, opts)
    else
      if current.activation_id == fresh.activation_id,
        do: {:ok, current},
        else: {:error, :not_found}
    end
  end

  defp refreshed_route(_, _, _, _, _), do: {:error, :not_found}
end
