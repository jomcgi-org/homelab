defmodule Mesh.IngressHeadersPropertyTest do
  @moduledoc """
  MESH-5 and MESH-6 for random browser and caller headers. MESH_INGRESS_FUZZ_SEEDS
  sets the number of seeds, and MESH_INGRESS_FUZZ_SEED the first one.
  """
  use ExUnit.Case, async: true
  import Mesh.Fuzz
  alias Mesh.{Config, Fuzz, RouteSync, TestSupport}
  alias Mesh.Adapter.Stub
  alias Mesh.Ingress.{Browser, ExtAuthz, Headers, Hostname}
  alias Mesh.IngressCorpus, as: Corpus

  @env "MESH_INGRESS_FUZZ"
  @seeds 300
  @issuers ["mesh", "https://mesh.example.net"]

  test "a failure shrinks to the items and parts that cause it" do
    fails = fn items ->
      if {:a, 1} in items and Enum.any?(items, &match?({:b, [_ | _]}, &1)), do: "both"
    end

    items = [{:c, 1}, {:a, 1}, {:c, 2}, {:b, [1, 2, 3]}, {:c, 3}]
    assert Fuzz.shrink(items, "first", fails) == {[{:a, 1}, {:b, [3]}], "both"}
  end

  test "MESH-6 no caller claim, credential or mesh cookie passes the request rewrite" do
    route = %{
      route_id: Hostname.mint_route_id(),
      owner_actor_uid: "uid-app",
      activation_id: "first",
      allow_groups: ["readers"]
    }

    principal = %{TestSupport.principal("a", "client") | groups: ["readers", "private"]}
    generate = fn -> with issuer <- Enum.random(@issuers), do: {issuer, Corpus.request(issuer)} end

    Fuzz.run(@env, @seeds, [:rejected, :rewritten, :untouched], generate, fn issuer, items ->
      headers = Corpus.headers(items)
      result = Headers.sanitize_request(headers, route, principal, mesh_issuer: issuer)
      token? = Corpus.mesh_token?(items, issuer)
      assert Headers.reject_mesh_issuer_auth?(headers, mesh_issuer: issuer) == token?

      if token? do
        assert result == {:error, :mesh_issuer_in_authorization}
        [:rejected]
      else
        assert {:ok, decision} = result
        assert_decision(items, headers, decision, identity(route, principal))
      end
    end)
  end

  test "MESH-5 and MESH-6 the complete check denies each ambiguous credential" do
    ingress = %{enabled: true, auth_host: "auth.example.net"}
    {:ok, config} = Config.validate(%{http: %{enabled: false}, wedges: %{ingress: ingress}})
    settings = [config: config, initial_policy: TestSupport.policy(), sink_fun: fn _ -> :ok end]
    opts = Mesh.Supervisor.names(__MODULE__) ++ settings
    start_supervised!({Mesh.Supervisor, opts})
    principal = %{TestSupport.principal("a", "client") | groups: ["readers", "private"]}
    Stub.put_token(opts[:stub], "a", principal)

    {:ok, route} =
      RouteSync.put_route(
        %{
          route_id: Hostname.mint_route_id(),
          shard: "test",
          tenant_id: "t",
          owner_actor_id: "app",
          owner_actor_uid: "uid-app",
          owner_zone: "reviewer",
          activation_id: "first",
          upstream_url: "http://127.0.0.1:9",
          allow_groups: ["readers"],
          interstitial_enabled: false
        },
        opts
      )

    generate = fn -> with issuer <- Enum.random(@issuers), do: {issuer, Corpus.request(issuer)} end

    Fuzz.run(@env, @seeds, [:denied, :rewritten, :untouched], generate, fn issuer, items ->
      sent = Corpus.headers(items)
      headers = [{"x-mesh-authorization", "Bearer a"} | sent]
      request = %{host: route.hostname, method: "GET", scheme: :https, path: "/", headers: headers}
      result = ExtAuthz.check(request, [mesh_issuer: issuer, rate_limit: 1_000_000] ++ opts)

      if Corpus.mesh_token?(items, issuer) or Corpus.ambiguous?(items) do
        assert {:deny, %{status: 401, body: "unauthorized"}} = result
        [:denied]
      else
        assert {:allow, decision} = result
        assert {"x-robots-tag", "noindex"} in decision.response_headers
        assert_decision(items, headers, decision, identity(route, principal))
      end
    end)
  end

  test "MESH-5 the response rewrite drops exactly the reserved and Domain cookies" do
    generate = fn -> {nil, Corpus.response()} end

    Fuzz.run(@env, @seeds, [:dropped, :kept], generate, fn _, items ->
      headers = for {_, name, value} <- items, do: {name, value}
      result = Headers.sanitize_response(headers)
      assert Headers.values(result, "x-robots-tag") == ["noindex"]
      assert List.delete(result, {"x-robots-tag", "noindex"}) == Corpus.kept(items)
      if Corpus.kept(items) == headers, do: [:kept], else: [:dropped]
    end)
  end

  test "MESH-5 a browser session needs exactly one mesh cookie in all Cookie fields" do
    generate = fn -> {nil, some(3, fn -> Corpus.cookie(3) end)} end
    outcomes = [:none, :session, :embed, :other, :duplicate, :tx, :duplicate_tx]

    Fuzz.run(@env, @seeds, outcomes, generate, fn _, items ->
      headers = Corpus.headers(items)
      sessions = Corpus.sessions(items)

      {seen, plain, embed} =
        case sessions do
          [] -> {:none, {:ok, nil}, {:ok, nil}}
          [{"__Host-mesh-session", _} = pair] -> {:session, {:ok, pair}, {:ok, pair}}
          [{"__Host-mesh-embed-session", _} = pair] -> {:embed, {:ok, nil}, {:ok, pair}}
          [_] -> {:other, {:ok, nil}, {:ok, nil}}
          _ -> {:duplicate, {:error, :duplicate_mesh_cookie}, {:error, :duplicate_mesh_cookie}}
        end

      assert Browser.extract_mesh_cookie(headers) == plain
      assert Browser.extract_mesh_cookie(headers, allow_iframe_embed: true) == embed

      {tx, expected} =
        case for {:mesh, "__Host-mesh-oauth-tx", value, _} <- Corpus.cookies(items), do: value do
          [] -> {:none, {:ok, nil}}
          [value] -> {:tx, {:ok, value}}
          _ -> {:duplicate_tx, {:error, :duplicate_mesh_cookie}}
        end

      assert Browser.extract_oauth_tx(headers) == expected
      [seen, tx]
    end)
  end

  test "MESH-5 an unsafe request needs one Origin field with the exact external origin" do
    Fuzz.run(@env, @seeds * 2, [:safe, :allowed, :denied], &origin_case/0, fn request, items ->
      headers = for {_, name, value} <- items, do: {name, value}
      upgrade? = Enum.any?(items, &(elem(&1, 0) == :websocket))
      origins = for {kind, _, _} <- items, kind in [:good, :bad], do: kind

      checked? =
        case request.method do
          "GET" -> upgrade?
          safe when safe in ["HEAD", "OPTIONS"] -> false
          _ -> true
        end

      %{method: method, scheme: scheme, host: host, port: port} = request
      result = Browser.check_origin(method, headers, scheme, host, port)

      cond do
        not checked? ->
          assert result == :ok
          [:safe]

        origins == [:good] ->
          assert result == :ok
          [:allowed]

        true ->
          assert result == {:error, :invalid_origin}
          [:denied]
      end
    end)
  end

  test "MESH-5 the frame policy holds only complete ancestor tokens" do
    generate = fn ->
      {not one_in(4), some(4, fn -> {:ancestor, some(6, &ancestor_part/0)} end)}
    end

    Fuzz.run(@env, @seeds, [:framed, :none], generate, fn allowed?, items ->
      ancestors = for {:ancestor, parts} <- items, do: Enum.join(parts)
      csp = Browser.iframe_csp(%{allow_iframe_embed: allowed?, frame_ancestors: ancestors})
      refute csp =~ ~r/[\x00-\x1f\x7f;,]/
      unsafe? = Enum.any?(ancestors, &(&1 == "" or String.contains?(&1, unsafe())))

      if allowed? and items != [] and not unsafe? do
        assert ["frame-ancestors" | ^ancestors] = String.split(csp, " ")
        [:framed]
      else
        assert csp == "frame-ancestors 'none'"
        [:none]
      end
    end)
  end

  ## Checks

  defp identity(route, principal) do
    %{tenant_id: tenant, actor_id: actor} = principal

    %{
      "x-mesh-user" => Headers.pseudonymous_user(route.route_id, tenant, actor),
      "x-mesh-groups" => "readers",
      "x-mesh-route-id" => route.route_id,
      "x-mesh-target-actor-uid" => "uid-app",
      "x-mesh-target-activation-id" => "first"
    }
  end

  defp assert_decision(items, headers, decision, identity) do
    Corpus.assert_upstream(items, decision.forwarded_headers, identity)
    names = for {name, _} <- headers, do: String.downcase(name, :ascii)
    mesh_cookie? = Enum.any?(Corpus.cookies(items), &(elem(&1, 0) == :mesh))
    removed = Enum.filter(names, &(Corpus.reserved?(&1) or (mesh_cookie? and &1 == "cookie")))
    assert Enum.sort(decision.remove_headers) == removed |> Enum.uniq() |> Enum.sort()

    # A field that needs no rewrite passes byte for byte, in its order.
    kept = Enum.reject(headers, fn {name, _} -> String.downcase(name, :ascii) in removed end)
    assert decision.forwarded_headers == kept ++ decision.set_headers
    if mesh_cookie?, do: [:rewritten], else: [:untouched]
  end

  ## Generators

  defp origin_case do
    scheme = Enum.random(["http", "https"])
    default = if scheme == "https", do: 443, else: 80
    port = Enum.random([nil, default, 80, 443, 8443])
    host = "app.example.net"
    bare = "#{scheme}://#{host}"
    full = "#{bare}:#{port || default}"
    good = if port in [nil, default], do: [bare, full], else: [full]
    other = if scheme == "https", do: "http", else: "https"

    bad =
      [
        "",
        "null",
        "#{scheme}://user@#{host}",
        "#{scheme}://#{host}@evil.example",
        "#{scheme}://evil.example",
        "#{other}://#{host}",
        "#{full}/",
        "#{full}/path",
        "#{full}#x",
        "#{full}?x",
        "#{full}0",
        "#{bare}:1",
        "#{bare}.",
        "#{bare}:",
        " #{full}",
        "#{full}, #{full}",
        String.upcase(full)
      ] ++ if(port in [nil, default], do: [], else: [bare])

    method = Enum.random(~w(GET GET HEAD OPTIONS POST PUT PATCH DELETE CONNECT PROPFIND get))
    scheme = if one_in(2), do: String.to_atom(scheme), else: scheme

    websocket = ["websocket", "WebSocket", "h2c, websocket "]

    items =
      some(3, fn ->
        case :rand.uniform(10) do
          n when n <= 5 -> {:good, mixed_case("origin"), Enum.random(good)}
          n when n <= 7 -> {:bad, mixed_case("origin"), Enum.random(bad)}
          8 -> {:other, mixed_case("upgrade"), Enum.random(["h2c", "websocket2", ""])}
          _ -> {:websocket, mixed_case("upgrade"), Enum.random(websocket)}
        end
      end)

    {%{method: method, scheme: scheme, host: host, port: port}, items}
  end

  defp unsafe, do: [";", ",", " ", "\t", "\n", "\r", "\v", "\f", <<0>>, <<0x1B>>, <<0x7F>>]

  defp ancestor_part do
    if one_in(25),
      do: Enum.random(unsafe()),
      else: Enum.random(["https://", "app.example.net", "*.", ":8443", "'self'", "a"])
  end
end
