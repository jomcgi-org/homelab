defmodule Mesh.IngressCorpus do
  @moduledoc """
  Random HTTP headers for the ingress property tests, and the rules that each
  upstream request and response must obey.

  Each item states what it is, so a check does not parse the text that the code
  under test parses. Each caller value that must not pass contains "evil".
  """
  import ExUnit.Assertions
  import Mesh.Fuzz

  @prefixes ["x-mesh-", "x-runtime-", "x-actor-", "x-forwarded-"]
  @forwarding ~w(forwarded x-envoy-external-address via x-real-ip traceparent tracestate baggage)
  @reserved @forwarding ++
              ~w(x-mesh-user x-mesh-groups x-mesh-route-id x-mesh-target-actor-uid
                 x-mesh-target-activation-id x-mesh-charge-handle x-mesh-forged x-mesh-
                 x-mesh-authorization x-runtime-ref x-runtime-owner x-actor-uid x-actor-id
                 x-forwarded-for x-forwarded-host x-forwarded-proto x-forwarded-port x-forwarded-user)
  # Names near the reserved ones belong to the application.
  @app ~w(x-app x-app x-meshy x-mesh x-actor x-runtime x-forwarded my-x-mesh-user accept-language)
  @mesh_cookies ~w(__Host-mesh-session __Host-mesh-embed-session __Host-mesh-oauth-tx
                   __Host-mesh-other __Host-mesh-)
  @app_cookies [
    "app=ok",
    "token=a=b==",
    "inner=__Host-mesh-session=mine",
    "__Host-app=1",
    "mesh-session=1",
    "my__Host-mesh-x=1",
    "bare",
    "empty=",
    "list=a,b",
    ~s(quoted="a b")
  ]

  @own_cookies ~w(app=1 __Host-app=a=b meshy=1 my-mesh-a=1 a=mesh-b a=domain=b =bare a)
  @attributes ["Path=/", " Secure", "HttpOnly", "SameSite=Lax", "Path=/domain"] ++
                ["Domains=a", "x-domain=a", "", " "]

  ## Requests

  @doc "Items of one request. Few cases carry a mesh token, so most of them pass."
  def request(issuer) do
    issuers = [issuer <> "2", String.upcase(issuer), "app"]
    issuers = if one_in(4), do: [issuer | issuers], else: issuers

    some(12, fn ->
      case :rand.uniform(10) do
        n when n <= 4 -> {:reserved, name(@reserved), spoof()}
        n when n <= 7 -> cookie()
        n when n <= 9 -> {:app, name(@app), Enum.random(["one", "two", "", " padded ", "a, b"])}
        10 -> {:auth, name(["authorization"]), some(3, fn -> credential(issuers) end)}
      end
    end)
  end

  defp name(names), do: names |> Enum.random() |> mixed_case()

  defp spoof, do: Enum.random(["evil", " evil ", "evil=1, evil=2", "00-evil-evil-01", "", "  "])

  @doc "One Cookie field. Its parts are `{:mesh, name, value, text}`, `{:app, text}` or `{:blank, text}`."
  def cookie(mesh \\ 5) do
    {:cookie, name(["cookie"]), some(5, fn -> cookie_part(mesh) end)}
  end

  defp cookie_part(mesh) do
    cond do
      one_in(mesh) -> mesh_cookie()
      one_in(5) -> {:blank, space()}
      true -> {:app, space() <> Enum.random(@app_cookies) <> space()}
    end
  end

  defp mesh_cookie do
    name = Enum.random(@mesh_cookies)
    name = if one_in(3), do: mixed_case(name), else: name

    if one_in(8) do
      {:mesh, name, "", space() <> name <> space()}
    else
      value = Enum.random(["evil", "evil=evil==", ""])
      {:mesh, name, value, space() <> name <> space() <> "=" <> value <> space()}
    end
  end

  # `{:jwt, issuer, text}` or `{:other, text}`.
  defp credential(issuers) do
    if one_in(3) do
      {:other,
       Enum.random([
         "Basic dXNlcjpwYXNz",
         "Bearer opaque",
         "bearer a.b.c",
         "Bearer a.!!.c",
         "Bearer a.#{encode("[1]")}.c",
         "Bearer",
         ""
       ])}
    else
      issuer = Enum.random(issuers)
      <<first, rest::binary>> = issuer
      escaped = "\\u00" <> Base.encode16(<<first>>, case: :lower) <> rest
      # The length of the subject changes the padding, and its text the alphabet.
      subject = String.slice("?>~ÿ?>~ÿ", 0, :rand.uniform(8))
      text = Enum.random([issuer, issuer, escaped])
      claims = Enum.shuffle([~s("iss" : "#{text}"), ~s("sub":"#{subject}")]) |> Enum.join(",")
      token = "eyJhIjoxfQ.#{encode("{#{claims}}")}.#{Enum.random(["", "sig", "s_-"])}"
      gap = Enum.random([" ", " ", "  ", "\t", " \t "])
      {:jwt, issuer, space() <> mixed_case("Bearer") <> gap <> token <> space()}
    end
  end

  defp encode(json), do: Base.url_encode64(json, padding: one_in(2))

  @doc "The header fields of the items."
  def headers(items), do: Enum.map(items, &field/1)

  defp field({:auth, name, parts}), do: {name, Enum.map_join(parts, ",", &text/1)}
  defp field({:cookie, name, parts}), do: {name, Enum.map_join(parts, ";", &text/1)}
  defp field({_, name, value}), do: {name, value}
  defp text(part), do: elem(part, tuple_size(part) - 1)

  @doc "True if an Authorization field carries a token of this issuer."
  def mesh_token?(items, issuer),
    do: [] != for({:auth, _, parts} <- items, {:jwt, ^issuer, _} <- parts, do: issuer)

  def cookies(items), do: for({:cookie, _, parts} <- items, part <- parts, do: part)

  @doc "The mesh cookies that can carry a session. The sign-in cookie cannot."
  def sessions(items) do
    for {:mesh, name, value, _} <- cookies(items), name != "__Host-mesh-oauth-tx", do: {name, value}
  end

  @doc "True if the request brings a second mesh credential, which no check may accept."
  def ambiguous?(items) do
    length(sessions(items)) > 1 or
      Enum.any?(items, &(elem(&1, 0) == :reserved and lower(elem(&1, 1)) == "x-mesh-authorization"))
  end

  def reserved?(name) do
    name = lower(name)
    name in @forwarding or Enum.any?(@prefixes, &String.starts_with?(name, &1))
  end

  @doc "What an upstream may see of the items. `identity` has the values that the mesh sets."
  def assert_upstream(items, headers, identity) do
    headers = for {name, value} <- headers, do: {lower(name), value}
    {mesh, app} = Enum.split_with(headers, fn {name, _} -> reserved?(name) end)
    names = Map.keys(identity) ++ ["x-mesh-charge-handle", "traceparent"]
    assert Enum.sort(names) == mesh |> Enum.map(&elem(&1, 0)) |> Enum.sort()
    mesh = Map.new(mesh)
    assert Map.take(mesh, Map.keys(identity)) == identity
    assert mesh["x-mesh-charge-handle"] =~ ~r/\A[a-zA-Z0-9_-]{32}\z/
    assert mesh["traceparent"] =~ ~r/\A00-[0-9a-f]{32}-[0-9a-f]{16}-01\z/

    # A random 32-char base64url charge handle can contain the substring "evil"
    # (~1 in 580k); check its exact value against caller-supplied values instead.
    caller_handles =
      for {:reserved, name, value} <- items, lower(name) == "x-mesh-charge-handle", do: String.trim(value)

    refute mesh["x-mesh-charge-handle"] in caller_handles

    for {name, value} <- headers, name != "x-mesh-charge-handle",
        do: refute(value =~ "evil", "#{name} has a caller value")

    kept = for {:app, text} <- cookies(items), do: String.trim(text)
    seen = for {"cookie", value} <- app, part <- String.split(value, ";"), do: String.trim(part)
    assert Enum.reject(seen, &(&1 == "")) == kept

    sent = for item <- items, elem(item, 0) in [:app, :auth], do: field(item)

    for name <- Enum.uniq(for {name, _} <- sent, do: lower(name)) do
      assert list(app, name) == list(sent, name), "#{name} changed"
    end
  end

  # A proxy may join the fields of one name, and drop an empty one.
  defp list(headers, name) do
    values = for {key, value} <- headers, lower(key) == name, do: value
    values |> Enum.join(",") |> String.split(",") |> Enum.map(&String.trim/1) |> Enum.reject(&(&1 == ""))
  end

  ## Responses

  @doc "Items of one response: `{:keep, name, value}` or `{:drop, name, value}`."
  def response do
    some(8, fn ->
      case :rand.uniform(6) do
        1 -> {:drop, name(["x-robots-tag"]), Enum.random(["index", "noindex", "all", ""])}
        2 -> {:keep, name(["x-app", "x-robots"]), Enum.random(["one", "two"])}
        _ -> set_cookie()
      end
    end)
  end

  defp set_cookie do
    own = Enum.random(@own_cookies)
    attributes = Enum.take_random(@attributes, :rand.uniform(4) - 1)

    case :rand.uniform(4) do
      1 ->
        prefix = mixed_case(Enum.random(["__Host-mesh-", "__Secure-mesh-", "mesh-"]))
        # A browser sends the value of a cookie without a name as it is.
        nameless = if one_in(4), do: "=" <> space(), else: ""
        pair = space() <> nameless <> prefix <> Enum.random(["session=evil", "=evil", "evil"])
        {:drop, name(["set-cookie"]), Enum.join([pair | attributes], ";")}

      2 ->
        value = Enum.random(["", "=" <> space() <> "example.net", "="])
        domain = space() <> mixed_case("Domain") <> space() <> value
        {:drop, name(["set-cookie"]), Enum.join([own | Enum.shuffle([domain | attributes])], ";")}

      _ ->
        {:keep, name(["set-cookie"]), Enum.join([space() <> own | attributes], ";")}
    end
  end

  @doc "The fields that the application may send to the browser, as `{name, value}`."
  def kept(items), do: for({:keep, name, value} <- items, do: {name, value})

  defp lower(name), do: String.downcase(name, :ascii)
end
