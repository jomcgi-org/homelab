defmodule Mesh.Ingress.Login do
  @moduledoc """
  Gateway-only OAuth state, one-time handoffs and route-scoped browser sessions.
  The trusted callback consumes state, validates the IdP response against the
  stored nonce and PKCE verifier, then issues a code for the verified principal.
  """
  use GenServer
  alias Mesh.{Keys, Principal, RouteSync}

  @max_ttl 30_000
  @type_header "mesh-session+jwt"
  # The runtime adapter gives a service the group of its zone with this prefix.
  @service_group "mesh-zone:"

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  defp call(opts, message) do
    GenServer.call(opts[:ingress_login] || opts[:login] || opts[:server] || __MODULE__, message)
  end

  @doc """
  Start a sign-in. With `:browser_binding`, only a callback that gives the same
  value completes it, so another browser cannot use the callback URL.
  """
  def start_oauth(route_id, return_to, opts \\ []) do
    verifier = random()
    challenge = Base.url_encode64(:crypto.hash(:sha256, verifier), padding: false)
    nonce = random()

    data = %{
      route_id: route_id,
      shard: opts[:shard],
      return_to: return_to,
      browser_binding: opts[:browser_binding],
      nonce: nonce,
      code_verifier: verifier,
      code_challenge: challenge
    }

    {host, state} = call(opts, {:store, :oauth, data})

    params = %{
      "response_type" => "code",
      "redirect_uri" => "https://#{host}/.mesh/oauth/callback",
      "state" => state,
      "nonce" => nonce,
      "code_challenge" => challenge,
      "code_challenge_method" => "S256"
    }

    ingress = ingress(opts)
    authorize =
      opts[:oidc_authorize_url] || ingress[:oidc_authorize_url] ||
        "https://#{host}/.mesh/oauth/authorize"

    settings = Map.new(opts[:oidc_params] || %{}, fn {k, v} -> {to_string(k), v} end)

    params =
      if client = ingress[:oidc_client_id],
        do: Map.merge(params, %{"client_id" => client, "scope" => "openid"}),
        else: params

    query = URI.encode_query(Map.merge(settings, params))

    {:ok,
     %{
       redirect_url: "#{authorize}?#{query}",
       state: state,
       nonce: nonce,
       code_verifier: verifier,
       code_challenge: challenge
     }}
  end

  def consume_oauth_state(state, opts \\ []), do: take(:oauth, state, opts)

  @doc """
  Exchange the provider code using the original PKCE verifier. The configured
  exchange function must validate the ID token signature, issuer, audience and
  expiry. Only its verified principal and signed nonce cross this boundary.
  """
  def complete_oauth(state, code, opts) do
    with true <- is_binary(code) and code != "",
         exchange = opts[:oidc_exchange] || (&provider_exchange(&1, &2, &3, opts)),
         {:ok, data} <- consume_oauth_state(state, opts),
         true <- same_browser?(data[:browser_binding], opts[:browser_binding]),
         challenge = Base.url_encode64(:crypto.hash(:sha256, data.code_verifier), padding: false),
         true <- Plug.Crypto.secure_compare(challenge, data.code_challenge),
         redirect = "https://#{call(opts, :config).host}/.mesh/oauth/callback",
         {:ok, %Principal{} = principal, nonce} <- exchange.(code, data.code_verifier, redirect),
         true <- is_binary(nonce) and Plug.Crypto.secure_compare(nonce, data.nonce),
         false <- Principal.expired?(principal),
         principal = drop_service_groups(principal),
         {:ok, handoff} <- issue_handoff_code(principal, data.route_id, opts) do
      {:ok,
       %{
         code: handoff,
         route_id: data.route_id,
         tenant_id: principal.tenant_id,
         shard: data[:shard] || opts[:shard] || "a"
       }}
    else
      _ -> {:error, :invalid_callback}
    end
  rescue
    _ -> {:error, :invalid_callback}
  catch
    _, _ -> {:error, :invalid_callback}
  end

  # Only the runtime can say that a caller is a service. An identity provider can
  # have a group of any name, and an app would take it for the service.
  defp drop_service_groups(principal) do
    update_in(principal.groups, fn groups ->
      Enum.reject(groups, &String.starts_with?(&1, @service_group))
    end)
  end

  defp same_browser?(nil, _), do: true

  defp same_browser?(stored, provided),
    do: is_binary(provided) and Plug.Crypto.secure_compare(provided, stored)

  defp ingress(opts), do: if(opts[:config], do: opts[:config].wedges.ingress, else: %{})

  defp provider_exchange(code, verifier, redirect, opts) do
    config = ingress(opts)
    finch = opts[:oidc_finch] || __MODULE__.Finch

    with secret when is_binary(secret) and secret != "" <-
           System.get_env(config.oidc_client_secret_env),
         body =
           URI.encode_query(%{
             grant_type: "authorization_code",
             client_id: config.oidc_client_id,
             client_secret: secret,
             redirect_uri: redirect,
             code: code,
             code_verifier: verifier
           }),
         headers = [{"content-type", "application/x-www-form-urlencoded"}],
         {:ok, %{"id_token" => token}} <-
           request_json(Finch.build(:post, config.oidc_token_url, headers, body), finch),
         {:ok, %{"keys" => keys}} <-
           request_json(Finch.build(:get, config.oidc_jwks_url), finch) do
      verify_id_token(token, keys, config)
    end
  end

  defp request_json(request, finch) do
    with {:ok, %Finch.Response{status: 200, body: body}} <-
           Finch.request(request, finch, receive_timeout: 5_000) do
      Jason.decode(body)
    else
      _ -> {:error, :provider_error}
    end
  end

  # Only trust the configured JWKS. Neither the key URL nor the set of
  # permitted algorithms comes from the unverified token.
  defp verify_id_token(token, keys, config) do
    issuer = config.oidc_issuer
    client = config.oidc_client_id
    now = System.system_time(:second)

    with {:ok, %{"kid" => kid, "alg" => alg}} when is_binary(kid) and kid != "" <-
           Jason.decode(JOSE.JWS.peek_protected(token)),
         true <- alg in ["RS256", "ES256", "EdDSA"],
         [jwk] <- Enum.filter(keys, &(&1["kid"] == kid)),
         true <- jwk["use"] in [nil, "sig"] and jwk["alg"] in [nil, alg],
         {true, %{fields: %{"iss" => ^issuer, "sub" => sub, "aud" => aud, "exp" => exp,
                            "iat" => iat, "nonce" => nonce} = claims}, _} <-
           JOSE.JWT.verify_strict(JOSE.JWK.from_map(jwk), [alg], token),
         true <- is_binary(sub) and String.trim(sub) != "",
         true <- is_integer(exp) and exp > now and is_integer(iat) and iat <= now,
         nbf = if(claims["nbf"] in [nil, :null], do: 0, else: claims["nbf"]),
         true <- is_integer(nbf) and nbf <= now,
         audiences = List.wrap(aud),
         true <- client in audiences and Enum.all?(audiences, &is_binary/1),
         azp = if(claims["azp"] == :null, do: nil, else: claims["azp"]),
         true <- azp == client or (length(audiences) == 1 and is_nil(azp)),
         actor_id = if(claims["actor_id"] in [nil, :null], do: sub, else: claims["actor_id"]),
         groups = if(claims["groups"] in [nil, :null], do: [], else: claims["groups"]),
         {:ok, principal} <-
           Principal.from_verified(%{
             tenant_id: claims["tenant_id"],
             actor_id: actor_id,
             zone: claims["zone"],
             groups: groups,
             expires_at: exp
           }) do
      {:ok, principal, nonce}
    else
      _ -> {:error, :invalid_token}
    end
  end

  @doc """
  Issue a one-time code. On an alias, the code and its cookie belong to the
  binding that is live now, so a rebind ends both.
  """
  def issue_handoff_code(%Principal{} = principal, route_id, opts \\ []) do
    data =
      case owner_binding(principal, route_id, opts) do
        nil -> {route_id, principal}
        binding -> {route_id, principal, binding}
      end

    {_, code} = call(opts, {:store, :handoff, data})
    {:ok, code}
  end

  # An alias of another tenant gives no binding. The gateway then refuses the
  # cookie, because the live route has one.
  defp owner_binding(%{tenant_id: tenant}, route_id, opts) do
    case RouteSync.named_route(route_id, opts) do
      {:ok, %{tenant_id: ^tenant} = route} -> RouteSync.owner_binding(route)
      _ -> nil
    end
  end

  # Route a take to the one ETS owner. Copying codes to multiple replicas
  # would let two partitions redeem the same code. Losing the owner fails closed.
  defp take(kind, token, opts) do
    with <<owner::binary-size(43), ".", _::binary-size(43)>> <- token,
         pid when is_pid(pid) <- call(opts, {:owner, owner}) do
      GenServer.call(pid, {:take, {kind, token}})
    else
      _ -> {:error, :invalid_code}
    end
  catch
    :exit, _ -> {:error, :invalid_code}
  end

  @spec exchange_handoff_code(String.t(), String.t(), keyword()) ::
          {:ok,
           %{
             cookie_name: String.t(),
             cookie_value: String.t(),
             set_cookie: String.t(),
             principal: Principal.t(),
             owner_binding: {String.t(), String.t(), non_neg_integer()} | nil
           }}
          | {:error, :invalid_code | :expired | :route_mismatch}
  def exchange_handoff_code(code, route_id, opts \\ []) do
    with {:ok, {^route_id, principal, binding}} <- take_handoff(code, opts),
         false <- Principal.expired?(principal) do
      config = call(opts, :config)
      embed = opts[:embed] == true

      exp =
        min(
          DateTime.to_unix(principal.expires_at),
          System.system_time(:second) + config.cookie_ttl_s
        )

      claims = %{
        "iss" => config.issuer,
        "exp" => exp,
        "route_id" => route_id,
        "embed" => embed,
        "tenant_id" => principal.tenant_id,
        "actor_id" => principal.actor_id,
        "zone" => principal.zone,
        "groups" => principal.groups
      }

      claims =
        if is_nil(principal.runtime_binding),
          do: claims,
          else: Map.put(claims, "runtime_binding", principal.runtime_binding)

      claims =
        case binding do
          nil ->
            claims

          {_, uid, generation} ->
            Map.merge(claims, %{"owner_actor_uid" => uid, "rebind_generation" => generation})
        end

      {kid, key} = Keys.current_key(:mesh_jwt, config.keys)
      header = %{"alg" => "EdDSA", "kid" => kid, "typ" => @type_header}
      {_, token} = JOSE.JWT.sign(key, header, claims) |> JOSE.JWS.compact()

      {name, attributes} =
        if embed,
          do: {"__Host-mesh-embed-session", "SameSite=None; Partitioned"},
          else: {"__Host-mesh-session", "SameSite=Lax"}

      cookie = "#{name}=#{token}; Path=/; Secure; HttpOnly; #{attributes}"

      {:ok,
       %{
         cookie_name: name,
         cookie_value: token,
         set_cookie: cookie,
         principal: principal,
         owner_binding: binding
       }}
    else
      {:ok, _} -> {:error, :route_mismatch}
      true -> {:error, :expired}
      error -> error
    end
  end

  defp take_handoff(code, opts) do
    with {:ok, {route_id, principal}} <- take(:handoff, code, opts),
         do: {:ok, {route_id, principal, nil}}
  end

  @spec verify_cookie(String.t(), String.t(), keyword()) ::
          {:ok, Principal.t()} | {:error, :invalid_cookie | :expired | :route_mismatch}
  def verify_cookie(token, route_id, opts \\ []) do
    with {:ok, principal, _binding} <- verify_bound_cookie(token, route_id, opts),
         do: {:ok, principal}
  end

  @doc """
  Verify a cookie and return the alias binding that it belongs to, or nil. The
  caller must compare it with `Mesh.RouteSync.owner_binding/1` of the live route.
  """
  def verify_bound_cookie(token, route_id, opts \\ []) do
    case authenticate_cookie(token, opts) do
      {:ok, principal, %{route_id: ^route_id, owner_binding: binding}} -> {:ok, principal, binding}
      {:ok, _, _} -> {:error, :route_mismatch}
      error -> error
    end
  end

  defp claimed_binding(%{"tenant_id" => tenant, "owner_actor_uid" => uid, "rebind_generation" => n}),
    do: {tenant, uid, n}

  defp claimed_binding(_), do: nil

  @doc """
  Authenticate before route lookup. The gateway must match the route, the cookie
  mode and, on an alias, the binding.
  """
  def authenticate_cookie(token, opts) do
    config = call(opts, :config)
    issuer = config.issuer

    with %{fields: %{"kid" => kid, "typ" => @type_header}} when is_binary(kid) <-
           JOSE.JWT.peek_protected(token),
         {:ok, key} <- Keys.get_key(:mesh_jwt, kid, config.keys),
         {true,
          %{
            fields:
              %{"iss" => ^issuer, "exp" => exp, "route_id" => route_id, "embed" => embed} = claims
          }, _}
         when is_integer(exp) and is_binary(route_id) and is_boolean(embed) <-
           JOSE.JWT.verify_strict(key, ["EdDSA"], token),
         {:ok, principal} <- Principal.from_verified(Map.put(claims, "expires_at", exp)) do
      if Principal.expired?(principal),
        do: {:error, :expired},
        else:
          {:ok, principal,
           %{route_id: route_id, embed: embed, owner_binding: claimed_binding(claims)}}
    else
      _ -> {:error, :invalid_cookie}
    end
  rescue
    # JOSE raises on malformed compact JWS inputs.
    _ -> {:error, :invalid_cookie}
  catch
    :throw, _ -> {:error, :invalid_cookie}
  end

  def confirm_interstitial(route_id, actor_id, opts \\ []),
    do: confirmation(opts, {:confirm, {:interstitial, route_id, actor_id}})

  def interstitial_confirmed?(route_id, actor_id, opts \\ []),
    do: confirmation(opts, {:confirmed?, {:interstitial, route_id, actor_id}})

  def confirm_wake_click(route_id, actor_id, opts \\ []),
    do: confirmation(opts, {:confirm, {:wake, route_id, actor_id}})

  def wake_click_confirmed?(route_id, actor_id, opts \\ []),
    do: confirmation(opts, {:confirmed?, {:wake, route_id, actor_id}})

  defp confirmation(opts, {_, {_, route, actor}} = message) do
    # Select outside the destination call to avoid reciprocal GenServer calls.
    owner = call(opts, {:confirmation_owner, route, actor})
    GenServer.call(owner, message)
  end

  defp random, do: Base.url_encode64(:crypto.strong_rand_bytes(32), padding: false)
  defp now, do: System.monotonic_time(:millisecond)

  @impl true
  def init(opts) do
    table = :ets.new(__MODULE__, [:private])

    owner = random()
    pg = opts[:pg] || :mesh_pg
    host = opts[:auth_host] || "auth.localhost"
    issuer = opts[:mesh_issuer] || "mesh"

    group = {__MODULE__, host, issuer, :confirmations}

    if Process.whereis(pg) do
      :ok = :pg.join(pg, {__MODULE__, host, issuer, owner}, self())
      :ok = :pg.join(pg, group, self())
    end

    config = %{
      host: host,
      keys: opts[:keys_server] || Keys,
      issuer: issuer,
      cookie_ttl_s: opts[:cookie_ttl_s] || 3600
    }

    Process.send_after(self(), :sweep, @max_ttl)

    {:ok,
     %{
       table: table,
       config: config,
       owner: owner,
       group: group,
       pg: pg,
       ttl: min(opts[:code_ttl_ms] || @max_ttl, @max_ttl)
     }}
  end

  @impl true
  def handle_call(:config, _, state), do: {:reply, state.config, state}

  def handle_call({:owner, owner}, _, %{owner: owner} = state), do: {:reply, self(), state}

  def handle_call({:owner, owner}, _, state) do
    group = {__MODULE__, state.config.host, state.config.issuer, owner}

    case :pg.get_members(state.pg, group) do
      [pid] -> {:reply, pid, state}
      _ -> {:reply, nil, state}
    end
  end

  def handle_call({:confirmation_owner, route, actor}, _, state) do
    members = :pg.get_members(state.pg, state.group)

    owner =
      Enum.max_by(members, fn pid ->
        :crypto.hash(:sha256, :erlang.term_to_binary({route, actor, pid}))
      end, fn -> self() end)

    {:reply, owner, state}
  end

  def handle_call({:store, kind, data}, _, state) do
    token = state.owner <> "." <> random()
    key = {kind, token}
    :ets.insert(state.table, {key, now() + state.ttl, data})
    {:reply, {state.config.host, token}, state}
  end

  def handle_call({:take, key}, _, state) do
    result =
      case :ets.take(state.table, key) do
        [{_, deadline, data}] -> if deadline > now(), do: {:ok, data}, else: {:error, :expired}
        [] -> {:error, :invalid_code}
      end

    {:reply, result, state}
  end

  def handle_call({:confirm, {kind, _, _} = key}, _, state) do
    ttl = if kind == :wake, do: state.ttl, else: state.config.cookie_ttl_s * 1000
    :ets.insert(state.table, {key, now() + ttl, true})
    {:reply, :ok, state}
  end

  def handle_call({:confirmed?, {kind, _, _} = key}, _, state) do
    entries =
      if kind == :wake, do: :ets.take(state.table, key), else: :ets.lookup(state.table, key)

    confirmed = Enum.any?(entries, fn {_, deadline, _} -> deadline > now() end)
    {:reply, confirmed, state}
  end

  @impl true
  def handle_info(:sweep, state) do
    :ets.select_delete(state.table, [{{:_, :"$1", :_}, [{:"=<", :"$1", now()}], [true]}])
    Process.send_after(self(), :sweep, @max_ttl)
    {:noreply, state}
  end
end
