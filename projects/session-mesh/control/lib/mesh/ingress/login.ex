defmodule Mesh.Ingress.Login do
  @moduledoc """
  Gateway-only OAuth state, one-time handoffs and route-scoped browser sessions.
  The trusted callback consumes state, validates the IdP response against the
  stored nonce and PKCE verifier, then issues a code for the verified principal.
  """
  use GenServer
  alias Mesh.{Keys, Principal}

  @max_ttl 30_000
  @type_header "mesh-session+jwt"

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  defp call(opts, message) do
    GenServer.call(opts[:ingress_login] || opts[:login] || opts[:server] || __MODULE__, message)
  end

  def start_oauth(route_id, return_to, opts \\ []) do
    verifier = random()
    challenge = Base.url_encode64(:crypto.hash(:sha256, verifier), padding: false)
    nonce = random()
    state = random()
    data = %{route_id: route_id, return_to: return_to, nonce: nonce, code_verifier: verifier}
    host = call(opts, {:store, {:oauth, state}, data})

    query =
      URI.encode_query(%{
        response_type: "code",
        redirect_uri: "https://#{host}/.mesh/oauth/callback",
        state: state,
        nonce: nonce,
        code_challenge: challenge,
        code_challenge_method: "S256"
      })

    {:ok,
     %{
       redirect_url: "https://#{host}/.mesh/oauth/authorize?#{query}",
       state: state,
       nonce: nonce,
       code_verifier: verifier,
       code_challenge: challenge
     }}
  end

  def consume_oauth_state(state, opts \\ []), do: call(opts, {:take, {:oauth, state}})

  def issue_handoff_code(%Principal{} = principal, route_id, opts \\ []) do
    code = random()
    call(opts, {:store, {:handoff, code}, {route_id, principal}})
    {:ok, code}
  end

  @spec exchange_handoff_code(String.t(), String.t(), keyword()) ::
          {:ok,
           %{
             cookie_name: String.t(),
             cookie_value: String.t(),
             set_cookie: String.t(),
             principal: Principal.t()
           }}
          | {:error, :invalid_code | :expired | :route_mismatch}
  def exchange_handoff_code(code, route_id, opts \\ []) do
    with {:ok, {^route_id, principal}} <- call(opts, {:take, {:handoff, code}}),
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
        "groups" => principal.groups,
        "runtime_binding" => principal.runtime_binding
      }

      {kid, key} = Keys.current_key(:mesh_jwt, config.keys)
      header = %{"alg" => "EdDSA", "kid" => kid, "typ" => @type_header}
      {_, token} = JOSE.JWT.sign(key, header, claims) |> JOSE.JWS.compact()

      {name, attributes} =
        if embed,
          do: {"__Host-mesh-embed-session", "SameSite=None; Partitioned"},
          else: {"__Host-mesh-session", "SameSite=Lax"}

      cookie = "#{name}=#{token}; Path=/; Secure; HttpOnly; #{attributes}"
      {:ok, %{cookie_name: name, cookie_value: token, set_cookie: cookie, principal: principal}}
    else
      {:ok, _} -> {:error, :route_mismatch}
      true -> {:error, :expired}
      error -> error
    end
  end

  @spec verify_cookie(String.t(), String.t(), keyword()) ::
          {:ok, Principal.t()} | {:error, :invalid_cookie | :expired | :route_mismatch}
  def verify_cookie(token, route_id, opts \\ []) do
    with {:ok, principal, ^route_id, _embed} <- authenticate_cookie(token, opts) do
      {:ok, principal}
    else
      {:ok, _, _, _} -> {:error, :route_mismatch}
      error -> error
    end
  end

  @doc "Authenticate before route lookup. The gateway must match both route and cookie mode."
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
        else: {:ok, principal, route_id, embed}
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
    do: call(opts, {:confirm, {:interstitial, route_id, actor_id}})

  def interstitial_confirmed?(route_id, actor_id, opts \\ []),
    do: call(opts, {:confirmed?, {:interstitial, route_id, actor_id}})

  def confirm_wake_click(route_id, actor_id, opts \\ []),
    do: call(opts, {:confirm, {:wake, route_id, actor_id}})

  def wake_click_confirmed?(route_id, actor_id, opts \\ []),
    do: call(opts, {:confirmed?, {:wake, route_id, actor_id}})

  defp random, do: Base.url_encode64(:crypto.strong_rand_bytes(32), padding: false)
  defp now, do: System.monotonic_time(:millisecond)

  @impl true
  def init(opts) do
    table = :ets.new(__MODULE__, [:private])

    config = %{
      keys: opts[:keys_server] || Keys,
      issuer: opts[:mesh_issuer] || "mesh",
      cookie_ttl_s: opts[:cookie_ttl_s] || 3600
    }

    Process.send_after(self(), :sweep, @max_ttl)

    {:ok,
     %{
       table: table,
       config: config,
       host: opts[:auth_host] || "auth.localhost",
       ttl: min(opts[:code_ttl_ms] || @max_ttl, @max_ttl)
     }}
  end

  @impl true
  def handle_call(:config, _, state), do: {:reply, state.config, state}

  def handle_call({:store, key, data}, _, state) do
    :ets.insert(state.table, {key, now() + state.ttl, data})
    {:reply, state.host, state}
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
