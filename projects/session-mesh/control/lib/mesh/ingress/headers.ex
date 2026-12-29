defmodule Mesh.Ingress.Headers do
  @moduledoc "Selective request and response rewrites for the sandbox boundary."
  alias Mesh.RouteSync

  @type t :: [{String.t(), String.t()}]
  @forwarding ~w(forwarded x-envoy-external-address via x-real-ip traceparent tracestate baggage)
  @reserved ~w(__host-mesh- __secure-mesh- mesh-)

  # A deployment can supply a shared :pseudonym_key across gateway replicas.
  # The standalone default is initialized after :crypto starts (never in @on_load,
  # which runs before NIF applications load in embedded OTP releases).
  def init_key do
    key = {__MODULE__, :pseudonym_key}

    case :persistent_term.get(key, nil) do
      nil ->
        value = :crypto.strong_rand_bytes(32)
        :persistent_term.put(key, value)
        value

      value ->
        value
    end
  end

  @doc """
  HPACK has names without a value in its static table, and the HTTP/2 decoder
  gives `nil` for an empty value of such a name. All other code needs a string.
  """
  def fill_empty(headers), do: Enum.map(headers, fn {name, value} -> {name, value || ""} end)

  def values(headers, name) do
    for {key, value} <- headers, lower(key) == name, do: value
  end

  # Bandit gives most names in lower case, and each request reads them many times.
  defp lower(name), do: if(lower?(name), do: name, else: String.downcase(name, :ascii))
  defp lower?(<<c, _::binary>>) when c in ?A..?Z, do: false
  defp lower?(<<_, rest::binary>>), do: lower?(rest)
  defp lower?(<<>>), do: true

  def reject_mesh_issuer_auth?(headers, opts \\ []) do
    issuer = opts[:mesh_issuer] || "mesh"

    Enum.any?(values(headers, "authorization"), fn header ->
      Enum.any?(String.split(header, ","), fn part ->
        with [payload] <-
               Regex.run(~r/\A\s*Bearer\s+[^.\s]+\.([^\s.]+)\.[^\s.]*\s*\z/i, part,
                 capture: :all_but_first
               ),
             {:ok, json} <- Base.url_decode64(payload, padding: false),
             {:ok, %{"iss" => ^issuer}} <- Jason.decode(json) do
          true
        else
          _ -> false
        end
      end)
    end)
  end

  def mesh_cookie?(name),
    do: String.starts_with?(String.downcase(String.trim(name), :ascii), "__host-mesh-")

  def strip_mesh_cookies(header) do
    parts = String.split(header, ";")
    kept = Enum.reject(parts, fn part -> mesh_cookie?(hd(String.split(part, "=", parts: 2))) end)

    case kept do
      ^parts when header != "" ->
        header

      _ ->
        case kept
             |> Enum.reject(&(String.trim(&1) == ""))
             |> Enum.join(";")
             |> String.trim_leading() do
          "" -> nil
          cookies -> cookies
        end
    end
  end

  @doc false
  def pseudonym_key(opts),
    do: opts[:pseudonym_key] || :persistent_term.get({__MODULE__, :pseudonym_key}, nil) || init_key()

  def pseudonymous_user(route_id, tenant_id, actor_id, opts \\ []) do
    key = pseudonym_key(opts)
    data = :erlang.term_to_binary({route_id, tenant_id, actor_id})
    mac = :crypto.mac(:hmac, :sha256, key, data)
    "u_" <> binary_part(Base.url_encode64(mac, padding: false), 0, 22)
  end

  def matched_groups(route, principal) do
    Enum.filter(Map.get(route, :allow_groups) || [], &(&1 in principal.groups))
  end

  @spec sanitize_request(t(), map(), Mesh.Principal.t(), keyword()) ::
          {:ok, %{set_headers: t(), remove_headers: [String.t()], forwarded_headers: t()}}
          | {:error, :mesh_issuer_in_authorization}
  def sanitize_request(headers, route, principal, opts \\ []) do
    if reject_mesh_issuer_auth?(headers, opts) do
      {:error, :mesh_issuer_in_authorization}
    else
      cookie = values(headers, "cookie") |> Enum.join("; ")
      clean = strip_mesh_cookies(cookie)
      rewrite = cookie != "" and clean != cookie

      {removed, kept} =
        Enum.split_with(headers, fn {key, _} ->
          name = lower(key)
          strip?(name) or (rewrite and name == "cookie")
        end)

      names = Enum.map(removed, fn {name, _} -> lower(name) end)
      set = verified_headers(route, principal, opts)
      set = if rewrite and clean != nil, do: [{"cookie", clean} | set], else: set

      {:ok, %{set_headers: set, remove_headers: Enum.uniq(names), forwarded_headers: kept ++ set}}
    end
  end

  defp strip?(name) do
    name in @forwarding or
      String.starts_with?(name, ["x-mesh-", "x-runtime-", "x-actor-", "x-forwarded-"])
  end

  defp verified_headers(route, principal, opts) do
    user = pseudonymous_user(RouteSync.binding_id(route), principal.tenant_id, principal.actor_id, opts)
    groups = matched_groups(route, principal)

    [
      {"x-mesh-route-id", route.route_id},
      {"x-mesh-target-actor-uid", route.owner_actor_uid},
      {"x-mesh-target-activation-id", route.activation_id || ""},
      {"x-mesh-user", user},
      {"x-mesh-groups", Enum.join(groups, ",")},
      {"x-mesh-charge-handle", Base.url_encode64(:crypto.strong_rand_bytes(24), padding: false)},
      {"traceparent", "00-#{hex(16)}-#{hex(8)}-01"}
    ]
  end

  defp hex(bytes), do: Base.encode16(:crypto.strong_rand_bytes(bytes), case: :lower)

  @spec sanitize_response(t(), keyword()) :: t()
  def sanitize_response(headers, _opts \\ []) do
    kept =
      Enum.reject(fill_empty(headers), fn {key, value} ->
        case lower(key) do
          "set-cookie" ->
            forbidden_set_cookie?(value)

          "x-robots-tag" ->
            true

          _ ->
            false
        end
      end)

    [{"x-robots-tag", "noindex"} | kept]
  end

  # Drop reserved mesh cookie names and any Set-Cookie carrying a Domain
  # attribute so upstream sandboxes can only set host-only cookies and never
  # toss cookies onto sibling subdomains or the auth host.
  defp forbidden_set_cookie?(value) do
    [pair | attrs] = String.split(value, ";")

    # A browser stores "=name=value" as a cookie without a name and sends back
    # "name=value", so the text after the first "=" can also be a reserved name.
    name =
      pair
      |> String.trim_leading()
      |> String.trim_leading("=")
      |> String.trim_leading()
      |> String.downcase(:ascii)

    String.starts_with?(name, @reserved) or
      Enum.any?(attrs, fn attr ->
        attr
        |> String.split("=", parts: 2)
        |> hd()
        |> String.trim()
        |> String.downcase(:ascii) == "domain"
      end)
  end
end
