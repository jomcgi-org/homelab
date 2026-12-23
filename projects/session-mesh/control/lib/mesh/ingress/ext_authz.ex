defmodule Mesh.Ingress.ExtAuthz do
  @moduledoc """
  Fail-closed ingress decision. The caller supplies the external scheme,
  authority and peer address from trusted transport metadata.
  """
  alias Mesh.{Policy, Principal, RouteSync, Runtime}
  alias Mesh.Ingress.{Browser, Headers, Hostname, Login, WakeGate}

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
      with {:ok, principal, credential} <- authenticate(request.headers, opts),
           :ok <- origin(request, credential),
           {:ok, host} <- hostname(request, opts[:sandbox_domain] || ingress[:sandbox_domain]),
           :ok <- bind_cookie(host, credential),
           {:ok, route} <- authorize(host, principal, credential, opts),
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
               {:ok, principal} <- Runtime.verify_caller(token, opts) do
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

  defp authenticate_cookie(nil, _), do: {:error, :unauthorized}

  defp authenticate_cookie({name, token}, opts) do
    embed = name == "__Host-mesh-embed-session"

    case Login.authenticate_cookie(token, opts) do
      {:ok, principal, id, ^embed} -> {:ok, principal, {:cookie, id, embed}}
      _ -> {:error, :unauthorized}
    end
  end

  defp origin(_, :bearer), do: :ok

  defp origin(request, {:cookie, _, _}) do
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

  defp hostname(request, domain) do
    with {:ok, host} <- Hostname.parse_host(request[:host], domain),
         false <- String.starts_with?(request[:path] || "/", "/.mesh/") do
      {:ok, host}
    else
      _ -> {:error, :not_found}
    end
  end

  defp bind_cookie(_, :bearer), do: :ok
  defp bind_cookie(%{route_id: id}, {:cookie, id, _}), do: :ok
  defp bind_cookie(_, _), do: {:error, :route_mismatch}

  defp authorize(host, principal, credential, opts) do
    with {:ok, route} <- RouteSync.lookup_route(host.route_id, opts),
         true <- route.hostname == host.host and route.shard == host.shard,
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
        match?({:cookie, _, true}, credential) and not route.allow_iframe_embed ->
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

  defp audience?(route, principal) do
    actors = route.allow_principals || []

    (actors == [] and route.allow_groups in [nil, []]) or principal.actor_id in actors or
      Headers.matched_groups(route, principal) != []
  end

  defp interstitial(request, route, principal, ingress, opts) do
    if route.interstitial_enabled and Map.get(ingress, :interstitial_enabled, true) and
         WakeGate.classify(request.method, request.headers) == :browser_nav and
         not Login.interstitial_confirmed?(route.route_id, principal.actor_id, opts) do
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

    callback =
      opts[:wake_fn] ||
        fn ->
          {module, runtime_opts} = Runtime.adapter(opts)

          module.wake(
            route.tenant_id,
            route.owner_actor_uid,
            route.activation_id || "",
            runtime_opts
          )
        end

    # A deny may arrive while the request waits for the runtime.
    with {:ok, :awake} <-
           WakeGate.handle_parked(
             request.method,
             request.headers,
             route,
             principal,
             callback,
             opts
           ),
         do: authorize(host, principal, credential, opts)
  end
end
