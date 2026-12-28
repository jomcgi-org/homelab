defmodule Mesh.IngressSecurityTest do
  use ExUnit.Case, async: true

  alias Mesh.{
    Adapter.Stub,
    Audit,
    Config,
    Keys,
    Policy,
    PolicyStore,
    Principal,
    RouteSync,
    TestSupport
  }

  alias Mesh.Ingress.{Browser, ExtAuthz, Headers, Hostname, Login, WakeGate}

  @domain "apps.example.net"
  @id "0123456789abcdef0123456789abcdef"
  @other "1123456789abcdef0123456789abcdef"
  @host "a-#{@id}.#{@domain}"
  @bearer {"x-mesh-authorization", "Bearer viewer"}
  @nav [{"accept", "application/json, text/html; charset=utf-8"}]
  @ws [{"Upgrade", "WebSocket"}]

  setup context do
    keys = start_supervised!({Keys, name: nil})

    login =
      start_supervised!(
        {Login,
         name: nil,
         keys_server: keys,
         auth_host: "auth.example.org",
         code_ttl_ms: context[:ttl] || 60_000,
         cookie_ttl_s: context[:cookie_ttl] || 300}
      )

    gate = start_supervised!({WakeGate, [name: nil] ++ (context[:caps] || [])})

    sync =
      start_supervised!(
        {RouteSync,
         name: nil, route_table: __MODULE__.Routes, sandbox_domain: @domain, pg: __MODULE__.PG}
      )

    audit = start_supervised!({Audit, name: nil})
    store = start_supervised!({PolicyStore, name: nil, table: __MODULE__.PolicyTable})

    policy =
      start_supervised!(
        {Policy,
         name: nil,
         table: __MODULE__.PolicyTable,
         store: store,
         audit_server: audit,
         initial_policy: TestSupport.policy()}
      )

    principal = %{TestSupport.principal("viewer", "client") | groups: ["private", "ops"]}
    stub = start_supervised!({Stub, tokens: %{"viewer" => principal}})

    opts = [
      keys_server: keys,
      ingress_login: login,
      wake_gate: gate,
      route_sync: sync,
      route_table: __MODULE__.Routes,
      policy: policy,
      sandbox_domain: @domain,
      config: Config.default(),
      stub: stub
    ]

    {:ok, route} =
      RouteSync.put_route(
        %{
          route_id: @id,
          tenant_id: "t",
          shard: "a",
          owner_zone: "reviewer",
          owner_actor_id: "target",
          owner_actor_uid: "uid-target",
          activation_id: "one",
          allow_groups: ["ops", "other"]
        },
        opts
      )

    %{opts: opts, principal: principal, route: route}
  end

  defp request(headers, fields \\ %{}) do
    Map.merge(%{host: @host, method: "GET", scheme: "https", headers: headers}, fields)
  end

  defp session(%{principal: principal, opts: opts}, extra \\ []) do
    {:ok, code} = Login.issue_handoff_code(principal, @id, opts)
    {:ok, result} = Login.exchange_handoff_code(code, @id, extra ++ opts)
    result
  end

  defp cookie(session), do: {"cookie", "#{session.cookie_name}=#{session.cookie_value}"}

  test "MESH-4 binds a single permanent DNS label and the assigned shard", %{opts: opts} do
    assert {:ok, %{host: @host, port: 8443}} = Hostname.parse_host(@host <> ":8443", @domain)
    assert {:allow, _} = ExtAuthz.check(request([@bearer]), opts)

    for host <- [
          "extra." <> @host,
          @host <> ".invalid",
          "a-#{@id}.sub.#{@domain}",
          "b-#{@id}.#{@domain}"
        ] do
      assert {:deny, %{status: 404}} = ExtAuthz.check(request([@bearer], %{host: host}), opts)
    end
  end

  test "MESH-5 compares the full Origin tuple on every unsafe request and upgrade" do
    for method <- ~w(GET HEAD OPTIONS) do
      assert :ok = Browser.check_origin(method, [], :https, @host, nil)
    end

    for {method, headers} <-
          [{"GET", @ws}, {"CONNECT", []}] ++ for(m <- ~w(POST PUT PATCH DELETE), do: {m, []}) do
      for origin <- ["https://#{@host}", "https://#{@host}:443"] do
        assert :ok =
                 Browser.check_origin(method, [{"Origin", origin} | headers], :https, @host, nil)
      end

      assert :ok =
               Browser.check_origin(
                 method,
                 [{"origin", "http://#{@host}"} | headers],
                 "http",
                 @host,
                 80
               )

      assert :ok =
               Browser.check_origin(
                 method,
                 [{"origin", "https://#{@host}:8443"} | headers],
                 "https",
                 @host,
                 8443
               )

      assert {:error, :invalid_origin} =
               Browser.check_origin(method, headers, "https", @host, 443)

      for bad <- [
            "null",
            "http://#{@host}",
            "https://a-#{@other}.#{@domain}",
            "https://#{@host}:8443",
            "https://user@#{@host}",
            "https://#{@host}/",
            "https://#{@host}#x"
          ] do
        assert {:error, :invalid_origin} =
                 Browser.check_origin(method, [{"origin", bad} | headers], "https", @host, 443)
      end

      origin = {"origin", "https://#{@host}"}

      assert {:error, :invalid_origin} =
               Browser.check_origin(method, [origin, origin | headers], "https", @host, 443)
    end
  end

  test "MESH-5 rejects duplicate and mixed cookies even across header fields",
       %{opts: opts} = ctx do
    first = cookie(session(ctx))

    for other <- [
          first,
          {"Cookie", "__Host-mesh-embed-session=abc"},
          {"cookie", "__HOST-MESH-other=value"}
        ] do
      for pairs <- [[first, other], [{"cookie", elem(first, 1) <> "; " <> elem(other, 1)}]] do
        assert {:error, :duplicate_mesh_cookie} = Browser.extract_mesh_cookie(pairs)
        assert {:deny, %{status: 401}} = ExtAuthz.check(request([@bearer | pairs]), opts)
      end
    end
  end

  test "MESH-5 removes reserved Set-Cookie fields and overrides conflicting robots tags" do
    app = [{"set-cookie", "app=one; Secure"}, {"set-cookie", "app2=two; Path=/"}]

    # A browser sends a cookie without a name back as its value alone.
    reserved =
      for start <- ["", "=", " = "],
          prefix <- ["__Host-mesh-", "__SECURE-mesh-", "mesh-"],
          do: {"Set-Cookie", start <> prefix <> "session=bad"}

    assert [{"x-robots-tag", "noindex"} | ^app] =
             Headers.sanitize_response([{"X-Robots-Tag", "index"} | app ++ reserved])

    # An HTTP/2 upstream can send an empty value, which HPACK decodes as nil.
    assert {"set-cookie", ""} in Headers.sanitize_response([{"set-cookie", nil}])
  end

  test "MESH-6 rejects mesh JWTs in application auth, even with another valid credential", ctx do
    token = session(ctx).cookie_value
    forged = {"Authorization", "bEaReR " <> token}
    assert Headers.reject_mesh_issuer_auth?([forged])

    assert {:error, :mesh_issuer_in_authorization} =
             Headers.sanitize_request([forged], ctx.route, ctx.principal)

    assert {:deny, %{status: 401}} = ExtAuthz.check(request([@bearer, forged]), ctx.opts)
    payload = Base.url_encode64(~s({"iss":"app"}), padding: false)
    app = {"authorization", "Bearer a.#{payload}.c"}
    assert Headers.reject_mesh_issuer_auth?([app], mesh_issuer: "app")

    for header <- [app, {"authorization", "Basic dXNlcg=="}, {"authorization", "Bearer api-key"}] do
      assert {:allow, result} = ExtAuthz.check(request([@bearer, header]), ctx.opts)
      assert header in result.forwarded_headers
    end
  end

  test "MESH-6 replaces untrusted selectors, narrows group claims and preserves application cookies",
       ctx do
    names =
      ~w(x-mesh-user X-Mesh-route-id x-mesh-forged x-actor-uid x-runtime-ref forwarded
              x-envoy-external-address x-forwarded-for x-forwarded-host x-forwarded-port x-forwarded-proto x-real-ip via traceparent)

    injected = for key <- names, do: {key, "spoofed"}
    app = "token=a=b==; a=2"
    assert is_nil(Headers.strip_mesh_cookies("__HOST-MESH-any=bad"))
    assert app == Headers.strip_mesh_cookies(app)

    headers = [
      @bearer,
      {"Cookie", "token=a=b==; __Host-mesh-session=secret"},
      {"cookie", "a=2"} | injected
    ]

    assert {:allow, decision} = ExtAuthz.check(request(headers), ctx.opts)
    forwarded = Map.new(decision.forwarded_headers)
    refute "spoofed" in Map.values(forwarded)
    for name <- names, do: assert(String.downcase(name) in decision.remove_headers)
    refute Map.has_key?(forwarded, "x-mesh-authorization")
    assert forwarded["cookie"] == app
    assert forwarded["x-mesh-route-id"] == @id
    assert forwarded["x-mesh-target-actor-uid"] == "uid-target"
    assert forwarded["x-mesh-target-activation-id"] == "one"
    assert forwarded["x-mesh-groups"] == "ops"
    assert forwarded["traceparent"] =~ ~r/\A00-[0-9a-f]{32}-[0-9a-f]{16}-01\z/
    user = forwarded["x-mesh-user"]
    assert user =~ ~r/\Au_[a-zA-Z0-9_-]{22}\z/
    assert user == Headers.pseudonymous_user(@id, "t", "viewer")
    refute user == Headers.pseudonymous_user(@other, "t", "viewer")
    refute user == Headers.pseudonymous_user(@id, "t2", "viewer")
    assert {:allow, again} = ExtAuthz.check(request(headers), ctx.opts)

    for key <- ["traceparent", "x-mesh-charge-handle"] do
      refute forwarded[key] == Map.new(again.set_headers)[key]
    end
  end

  test "OAuth has one fixed callback, one-time PKCE state and a 30 second upper bound", %{
    opts: opts
  } do
    assert {:ok, oauth} = Login.start_oauth(@id, "/original", opts)
    query = URI.decode_query(URI.parse(oauth.redirect_url).query)
    assert query["redirect_uri"] == "https://auth.example.org/.mesh/oauth/callback"
    assert query["code_challenge_method"] == "S256"

    assert query["code_challenge"] ==
             Base.url_encode64(:crypto.hash(:sha256, oauth.code_verifier), padding: false)

    assert query["state"] == oauth.state
    assert query["nonce"] == oauth.nonce
    refute String.contains?(oauth.redirect_url, oauth.code_verifier)

    assert {:ok, %{route_id: @id, return_to: "/original"} = stored} =
             Login.consume_oauth_state(oauth.state, opts)

    assert stored.nonce == oauth.nonce and stored.code_verifier == oauth.code_verifier
    assert {:error, :invalid_code} = Login.consume_oauth_state(oauth.state, opts)
    assert :sys.get_state(opts[:ingress_login]).ttl == 30_000
  end

  test "only one concurrent handoff succeeds, and route and signature bind the cookie", ctx do
    %{opts: opts, principal: principal} = ctx
    {:ok, wrong} = Login.issue_handoff_code(principal, @id, opts)
    assert {:error, :route_mismatch} = Login.exchange_handoff_code(wrong, @other, opts)
    assert {:error, :invalid_code} = Login.exchange_handoff_code(wrong, @id, opts)
    {:ok, code} = Login.issue_handoff_code(principal, @id, opts)

    results =
      1..8
      |> Task.async_stream(fn _ -> Login.exchange_handoff_code(code, @id, opts) end)
      |> Enum.to_list()

    assert 7 == Enum.count(results, &(&1 == {:ok, {:error, :invalid_code}}))
    assert [result] = for({:ok, {:ok, result}} <- results, do: result)
    token = result.cookie_value

    assert result.set_cookie ==
             "__Host-mesh-session=#{token}; Path=/; Secure; HttpOnly; SameSite=Lax"

    assert {:ok, verified} = Login.verify_cookie(token, @id, opts)
    assert Principal.actor_uid(verified) == Principal.actor_uid(principal)
    assert verified.groups == principal.groups
    assert {:error, :route_mismatch} = Login.verify_cookie(token, @other, opts)
    assert {:error, :invalid_cookie} = Login.verify_cookie(token <> "broken", @id, opts)
    assert {:ok, _} = Keys.rotate(:mesh_jwt, opts[:keys_server])
    assert {:ok, _} = Login.verify_cookie(token, @id, opts)
    assert {:ok, _} = Keys.rotate(:mesh_jwt, opts[:keys_server])
    assert {:error, :invalid_cookie} = Login.verify_cookie(token, @id, opts)
  end

  test "human OIDC sessions without runtime_binding round-trip cleanly and sanitize_response drops Domain cookies",
       %{opts: opts} do
    {:ok, human} =
      Principal.from_verified(%{
        tenant_id: "t",
        actor_id: "human-oidc-sub",
        zone: "human_operator",
        groups: ["authentik Admins"],
        expires_at: System.system_time(:second) + 600
      })

    {:ok, code} = Login.issue_handoff_code(human, @id, opts)
    assert {:ok, result} = Login.exchange_handoff_code(code, @id, opts)
    refute Map.has_key?(JOSE.JWT.peek_payload(result.cookie_value).fields, "runtime_binding")
    assert {:ok, verified} = Login.verify_cookie(result.cookie_value, @id, opts)
    assert verified.actor_id == "human-oidc-sub"
    assert verified.runtime_binding == nil
    assert verified.groups == ["authentik Admins"]

    sanitized =
      Headers.sanitize_response([
        {"Set-Cookie", "app=ok; Path=/; HttpOnly; Secure"},
        {"Set-Cookie", "toss=bad; Domain=.example.org; Path=/"},
        {"set-cookie", "toss2=bad;  DOMAIN = example.org"},
        {"Set-Cookie", "__Host-mesh-session=forged; Path=/; Secure"},
        {"Set-Cookie", "mesh-custom=forged; Path=/"},
        {"X-Robots-Tag", "all"}
      ])

    assert sanitized == [
             {"x-robots-tag", "noindex"},
             {"Set-Cookie", "app=ok; Path=/; HttpOnly; Secure"}
           ]
  end

  @tag ttl: 0
  test "expired state and handoff cannot be consumed", %{opts: opts, principal: principal} do
    {:ok, code} = Login.issue_handoff_code(principal, @id, opts)
    assert {:error, :expired} = Login.exchange_handoff_code(code, @id, opts)
    {:ok, oauth} = Login.start_oauth(@id, "/", opts)
    assert {:error, :expired} = Login.consume_oauth_state(oauth.state, opts)
  end

  @tag cookie_ttl: 0
  test "expired signed sessions fail before route discovery", ctx do
    result = session(ctx)
    assert {:error, :expired} = Login.verify_cookie(result.cookie_value, @id, ctx.opts)
    assert {:deny, %{status: 401}} = ExtAuthz.check(request([cookie(result)]), ctx.opts)
  end

  test "MESH-5 requires exact Origin only with cookie auth and binds iframe opt-in to the route",
       ctx do
    regular = cookie(session(ctx))
    post = %{method: "POST", port: 8443}
    assert {:allow, _} = ExtAuthz.check(request([@bearer], post), ctx.opts)
    assert {:deny, %{status: 403}} = ExtAuthz.check(request([regular], post), ctx.opts)
    assert {:deny, %{status: 403}} = ExtAuthz.check(request([regular | @ws]), ctx.opts)

    assert {:allow, ok} =
             ExtAuthz.check(
               request([regular, {"origin", "https://#{@host}:8443"}], post),
               ctx.opts
             )

    assert {"content-security-policy", "frame-ancestors 'none'"} in ok.response_headers

    assert {:deny, %{status: 401}} =
             ExtAuthz.check(request([regular], %{host: "a-#{@other}.#{@domain}"}), ctx.opts)

    embed = session(ctx, embed: true)

    assert embed.set_cookie ==
             "__Host-mesh-embed-session=#{embed.cookie_value}; Path=/; Secure; HttpOnly; SameSite=None; Partitioned"

    assert {:deny, %{status: 401}} = ExtAuthz.check(request([cookie(embed)]), ctx.opts)
    route = %{ctx.route | allow_iframe_embed: true, route_epoch: 2}
    assert Browser.iframe_csp(route) == "frame-ancestors 'none'"

    {:ok, _} =
      RouteSync.put_route(
        %{route | frame_ancestors: ["https://app.example.org", "'self'"]},
        ctx.opts
      )

    assert {:allow, decision} = ExtAuthz.check(request([cookie(embed)]), ctx.opts)

    assert {"content-security-policy", "frame-ancestors https://app.example.org 'self'"} in decision.response_headers

    renamed = {"cookie", "__Host-mesh-session=" <> embed.cookie_value}
    assert {:deny, %{status: 401}} = ExtAuthz.check(request([renamed]), ctx.opts)
  end

  test "MESH-7 returns identical pre-auth failures, including malformed credentials and hosts",
       ctx do
    {:ok, _} = RouteSync.put_route(%{ctx.route | parked: true, route_epoch: 2}, ctx.opts)
    owner = self()
    opts = [wake_fn: fn -> send(owner, :woke) end] ++ ctx.opts

    expected =
      {:deny, %{status: 401, headers: [{"x-robots-tag", "noindex"}], body: "unauthorized"}}

    for host <- [@host, "a-#{@other}.#{@domain}", "bad.host"],
        headers <- [
          [],
          [{"x-mesh-authorization", "Bearer unknown"}],
          [@bearer, @bearer],
          [{"cookie", "__Host-mesh-session=malformed"}],
          [{"cookie", "__Host-mesh-session=a.b.c"}]
        ] do
      assert ^expected = ExtAuthz.check(request(headers, %{host: host}), opts)
    end

    refute_received :woke
  end

  test "MESH-7 redirects unauthenticated browser navigations identically without waking", ctx do
    {:ok, _} = RouteSync.put_route(%{ctx.route | parked: true, route_epoch: 2}, ctx.opts)
    owner = self()
    opts = [wake_fn: fn -> send(owner, :woke) end] ++ ctx.opts

    redirect =
      {:deny,
       %{
         status: 302,
         headers: [
           {"location", "/.mesh/login"},
           {"cache-control", "no-store"},
           {"referrer-policy", "no-referrer"},
           {"x-robots-tag", "noindex"}
         ],
         body: ""
       }}

    for host <- [@host, "a-#{@other}.#{@domain}", "bad.host"],
        headers <- [
          @nav,
          [{"sec-fetch-mode", "navigate"} | @nav],
          [{"cookie", "__Host-mesh-session=malformed"} | @nav],
          [{"cookie", "__Host-mesh-session=a.b.c"} | @nav]
        ] do
      assert ^redirect = ExtAuthz.check(request(headers, %{host: host}), opts)
    end

    # Programmatic requests, non-navigate fetches and bearer failures stay 401.
    for headers <- [
          [{"sec-fetch-mode", "cors"} | @nav],
          [{"sec-fetch-mode", "same-origin"} | @nav],
          [{"x-mesh-authorization", "Bearer unknown"} | @nav],
          [{"cookie", "__Host-mesh-session=a; __Host-mesh-session=b"} | @nav]
        ] do
      assert {:deny, %{status: 401, body: "unauthorized"}} =
               ExtAuthz.check(request(headers), opts)
    end

    assert {:deny, %{status: 401, body: "unauthorized"}} =
             ExtAuthz.check(request(@nav, %{method: "POST"}), opts)

    # An embed cookie on a non-embeddable route stays 401 and never loops to login.
    embed = session(ctx, embed: true)

    assert {:deny, %{status: 401, body: "unauthorized"}} =
             ExtAuthz.check(request([cookie(embed) | @nav]), opts)

    refute_received :woke
  end

  defmodule Recorder do
    def verify_caller(token, opts) do
      send(opts[:observer], {:verify, token})
      # A lookup that runs beside this call has the time to start.
      Process.sleep(50)
      with :error <- Map.fetch(opts[:callers], token), do: {:error, :unauthorized}
    end

    def resolve_endpoint("t", uid, opts) do
      send(opts[:observer], :resolve)
      opts[:during].()

      {:ok,
       %{
         runtime_binding: %{actor_uid: uid, activation_id: "next"},
         upstream_uri: "http://192.0.2.9:80",
         parked: false
       }}
    end
  end

  test "MESH-7 only an authorized caller causes an endpoint lookup, also on an expired route",
       ctx do
    named = %{ctx.route | route_epoch: 2, endpoint_name: "web", endpoint_verified_at_ms: 1}
    {:ok, route} = RouteSync.put_route(named, ctx.opts)
    callers = %{"viewer" => ctx.principal, "outsider" => %{ctx.principal | groups: []}}
    runtime = {Recorder, [observer: self(), callers: callers, during: fn -> :ok end]}
    opts = [runtime: runtime] ++ ctx.opts

    check = fn token, host ->
      ExtAuthz.check(request([{"x-mesh-authorization", "Bearer " <> token}], %{host: host}), opts)
    end

    assert {:deny, %{status: 401}} = ExtAuthz.check(request([]), opts)
    # A known and an unknown route give the same answer after the same calls.
    assert {:deny, %{status: 401}} = denied = check.("unknown", @host)
    assert denied == check.("unknown", "a-#{@other}.#{@domain}")
    for _ <- 1..2, do: assert_received({:verify, "unknown"})

    # An authenticated caller outside the audience causes no lookup either.
    assert {:deny, %{status: 403}} = check.("outsider", @host)
    refute_received :resolve
    assert {:ok, ^route} = RouteSync.lookup_route(route.route_id, ctx.opts)

    assert {:allow, %{route: %{activation_id: "next", route_epoch: 3}}} = check.("viewer", @host)
    assert_received :resolve
    # The binding is fresh now.
    assert {:allow, %{route: %{route_epoch: 3}}} = check.("viewer", @host)
    refute_received :resolve
  end

  test "MESH-7 a deny that arrives during the endpoint lookup refuses the request", ctx do
    named = %{ctx.route | route_epoch: 2, endpoint_name: "web", endpoint_verified_at_ms: 1}
    {:ok, _} = RouteSync.put_route(named, ctx.opts)
    uid = Principal.actor_uid(ctx.principal)
    deny = fn -> {:ok, _} = RouteSync.revoke_principal("t", uid, ctx.opts) end
    runtime = {Recorder, [observer: self(), callers: %{"viewer" => ctx.principal}, during: deny]}
    opts = [runtime: runtime] ++ ctx.opts
    assert {:deny, %{status: 404}} = ExtAuthz.check(request([@bearer]), opts)
    assert_received :resolve
  end

  test "MESH-7 rate limit is per peer and runs before authentication", ctx do
    opts = [rate_limit: 1, rate_window_ms: 60_000] ++ ctx.opts
    assert {:deny, %{status: 401}} = ExtAuthz.check(request([]), opts)
    assert {:deny, %{status: 429}} = ExtAuthz.check(request([@bearer]), opts)
    assert {:allow, _} = ExtAuthz.check(request([@bearer], %{remote_ip: {127, 0, 0, 1}}), opts)

    assert {:deny, %{status: 503}} =
             ExtAuthz.check(request([@bearer]), [wake_gate: :missing_gate] ++ opts)
  end

  test "omitted audiences defer to policy and empty audiences deny everyone", ctx do
    unrestricted = %{ctx.route | allow_principals: nil, allow_groups: nil, allow_zones: nil}
    assert ExtAuthz.audience?(unrestricted, ctx.principal)

    for {field, epoch} <- Enum.with_index([:allow_principals, :allow_groups, :allow_zones], 2) do
      grant = Map.put(%{unrestricted | route_epoch: epoch}, field, [])
      {:ok, _} = RouteSync.put_route(grant, ctx.opts)
      assert {:deny, %{status: 403}} = ExtAuthz.check(request([@bearer]), ctx.opts)
    end

    {:ok, _} =
      RouteSync.put_route(
        %{unrestricted | route_epoch: 5, allow_principals: [], allow_zones: ["client"]},
        ctx.opts
      )

    assert {:allow, _} = ExtAuthz.check(request([@bearer]), ctx.opts)
  end

  test "named runtime endpoints recheck suspension, replacement and IP changes", ctx do
    opts = [runtime_fallback: true, endpoint_ttl_ms: 0] ++ ctx.opts
    host = "a-#{@other}.#{@domain}"
    req = request([@bearer], %{host: host})

    Stub.put_route(opts[:stub], "t", @other, %Mesh.V1.LookupRouteResponse{
      tenant_id: "t",
      actor_uid: "app",
      zone: "reviewer",
      endpoint: "web",
      route_epoch: 1
    })

    put = fn id, url, parked ->
      Stub.put_endpoint(opts[:stub], "t", "app", %{
        runtime_binding: %{actor_uid: "app", activation_id: id},
        parked: parked,
        upstream_uri: url
      })
    end

    put.("", "http://192.0.2.1", false)
    assert {:deny, %{status: 404}} = ExtAuthz.check(req, opts)
    put.("first", "http://192.0.2.1", false)
    assert {:allow, %{route: initial}} = ExtAuthz.check(req, opts)
    assert initial.activation_id == "first"
    assert initial.upstream_url == "http://192.0.2.1"
    assert is_integer(initial.endpoint_verified_at_ms)
    assert {:allow, %{route: unchanged}} = ExtAuthz.check(req, opts)
    assert unchanged.route_epoch == initial.route_epoch

    put.("first", "http://192.0.2.2", false)
    assert {:allow, %{route: moved}} = ExtAuthz.check(req, opts)
    assert moved.upstream_url == "http://192.0.2.2"
    assert moved.route_epoch == initial.route_epoch + 1

    put.("second", "http://192.0.2.3", false)
    assert {:allow, %{route: replaced}} = ExtAuthz.check(req, opts)
    assert replaced.activation_id == "second"
    assert replaced.route_epoch == moved.route_epoch + 1

    put.("second", nil, false)
    assert {:deny, %{status: 404}} = ExtAuthz.check(req, opts)
    assert {:ok, %{upstream_url: nil}} = RouteSync.lookup_route(@other, opts)

    for empty <- ["", nil] do
      put.("second", empty, true)
      assert {:deny, %{status: 503}} = ExtAuthz.check(req, opts)
      assert {:ok, %{parked: true, upstream_url: nil}} = RouteSync.lookup_route(@other, opts)
    end

    assert Stub.wakes(opts[:stub]) == List.duplicate({"t", "app", "second"}, 2)

    wake = fn ->
      put.("third", "https://192.0.2.4", false)
      {:ok, %{runtime_binding: %{actor_uid: "app", activation_id: "third"}}}
    end

    assert {:allow, %{route: %{activation_id: "third", upstream_url: "https://192.0.2.4"}}} =
             ExtAuthz.check(req, [wake_fn: wake] ++ opts)
  end

  test "MESH-1 and MESH-3 audience grants can only narrow a directed edge", ctx do
    for {token, viewer} <- [
          {"foreign", %{ctx.principal | tenant_id: "foreign"}},
          {"reverse", %{ctx.principal | zone: "reviewer"}}
        ] do
      Stub.put_token(ctx.opts[:stub], token, viewer)

      assert {:deny, %{status: 404}} =
               ExtAuthz.check(request([{"x-mesh-authorization", "Bearer " <> token}]), ctx.opts)
    end

    {:ok, route} =
      RouteSync.put_route(%{ctx.route | route_epoch: 2, allow_groups: ["missing"]}, ctx.opts)

    assert {:deny, %{status: 403}} = ExtAuthz.check(request([@bearer]), ctx.opts)

    {:ok, _} =
      RouteSync.put_route(%{route | route_epoch: 3, allow_principals: ["viewer"]}, ctx.opts)

    assert {:allow, _} = ExtAuthz.check(request([@bearer]), ctx.opts)

    policy = %{
      version: 2,
      tenants: %{
        "t" => %{rules: [%{from_zone: "client", to_zone: "reviewer", capabilities: [:discover]}]}
      }
    }

    assert {:ok, _} = Policy.reload(policy, ctx.opts)
    assert {:deny, %{status: 403}} = ExtAuthz.check(request([@bearer]), ctx.opts)
  end

  test "first visit interstitial precedes wake and scopes confirmation by route and actor", ctx do
    {:ok, _} = RouteSync.put_route(%{ctx.route | parked: true, route_epoch: 2}, ctx.opts)
    owner = self()

    opts =
      [
        wake_fn: fn ->
          send(owner, :wake)
          :ok
        end
      ] ++ ctx.opts

    req = request([cookie(session(ctx)) | @nav])
    assert {:deny, %{status: 200, body: html}} = ExtAuthz.check(req, opts)
    assert html =~ "/.mesh/interstitial/confirm"
    refute_received :wake
    assert :ok = Login.confirm_interstitial(@id, "viewer", opts)
    refute Login.interstitial_confirmed?(@other, "viewer", opts)
    refute Login.interstitial_confirmed?(@id, "someone-else", opts)
    assert {:deny, %{status: 202, headers: headers}} = ExtAuthz.check(req, opts)
    assert {"refresh", "2"} in headers
    assert_receive :wake
  end

  test "an iframe allowlist does not let an embedder frame the gateway wake prompt", ctx do
    route = %{
      ctx.route
      | route_epoch: 2,
        parked: true,
        allow_iframe_embed: true,
        frame_ancestors: ["https://app.example.org"]
    }

    {:ok, _} = RouteSync.put_route(route, ctx.opts)
    req = request([cookie(session(ctx, embed: true)), {"sec-fetch-site", "cross-site"}])
    assert {:deny, %{status: 200, headers: headers, body: body}} = ExtAuthz.check(req, ctx.opts)
    assert body =~ "Click to wake"
    assert {"content-security-policy", "frame-ancestors 'none'"} in headers
    assert Stub.wakes(ctx.opts[:stub]) == []
  end

  test "MESH-7 blocks sibling, cross-site and unknown initiators until an explicit click", ctx do
    owner = self()

    wake = fn ->
      send(owner, :wake)
      :ok
    end

    for value <- ["same-site", "cross-site", "unknown", ""] do
      headers = [{"Sec-Fetch-Site", value}]
      assert Browser.wake_click_required?(headers)

      assert {:respond, 200, _, html} =
               WakeGate.handle_parked("GET", headers, ctx.route, ctx.principal, wake, ctx.opts)

      assert html =~ "/.mesh/wake/confirm"
      refute_received :wake
    end

    assert Browser.wake_click_required?([
             {"sec-fetch-site", "none"},
             {"sec-fetch-site", "same-site"}
           ])

    for headers <- [[], [{"sec-fetch-site", "none"}], [{"sec-fetch-site", "same-origin"}]] do
      refute Browser.wake_click_required?(headers)
    end

    :ok = Login.confirm_wake_click(@id, "viewer", ctx.opts)
    refute Login.wake_click_confirmed?(@other, "viewer", ctx.opts)

    assert {:ok, :awake} =
             WakeGate.handle_parked(
               "GET",
               [{"sec-fetch-site", "same-site"}],
               ctx.route,
               ctx.principal,
               wake,
               ctx.opts
             )

    assert_received :wake
    refute Login.wake_click_confirmed?(@id, "viewer", ctx.opts)
  end

  test "MESH-7 bounds API, gRPC and upgrade waits with protocol-specific failures", ctx do
    opts = [wake_timeout_ms: 10, cold_wake_timeout_ms: 10] ++ ctx.opts
    stalled = fn -> Process.sleep(:infinity) end

    park = fn method, headers ->
      WakeGate.handle_parked(method, headers, ctx.route, ctx.principal, stalled, opts)
    end

    assert {:respond, 503, [{"retry-after", "2"}, {"x-robots-tag", "noindex"}], _} =
             park.("POST", [])

    assert {:respond, 200, grpc, ""} = park.("POST", [{"content-type", "application/grpc+proto"}])

    assert grpc == [
             {"content-type", "application/grpc"},
             {"grpc-status", "14"},
             {"grpc-message", "wake timeout"},
             {"retry-after", "2"}
           ]

    for {method, headers} <- [{"GET", @ws ++ @nav}, {"CONNECT", []}] do
      assert {:respond, 503, [{"x-robots-tag", "noindex"}], "wake timeout"} =
               park.(method, headers)
    end

    assert {:respond, 202, _, _} = park.("GET", @nav)

    assert_eventually(fn ->
      match?({:respond, 503, _, "<p>Wake timeout</p>"}, park.("GET", @nav))
    end)
  end

  test "a browser wake outlives the limit of a blocked request that joins it", ctx do
    opts = [wake_timeout_ms: 50, cold_wake_timeout_ms: 10_000] ++ ctx.opts
    owner = self()

    wake = fn ->
      send(owner, {:waking, self()})
      receive do: (:finish -> :ok)
    end

    park = fn method, headers ->
      WakeGate.handle_parked(method, headers, ctx.route, ctx.principal, wake, opts)
    end

    assert {:respond, 202, headers, _} = park.("GET", @nav)
    assert {"refresh", "2"} in headers
    assert_receive {:waking, worker}

    # The request ends at its own limit and does not stop the wake.
    assert {:respond, 503, _, "wake timeout"} = park.("POST", [])
    assert Process.alive?(worker)
    assert {:respond, 202, _, _} = park.("GET", @nav)
    assert map_size(:sys.get_state(ctx.opts[:wake_gate]).usage) == 2

    send(worker, :finish)
    assert_eventually(fn -> park.("GET", @nav) == {:ok, :awake} end)
    refute_received {:waking, _}
    assert :sys.get_state(ctx.opts[:wake_gate]).usage == %{}
  end

  test "a browser that joins the wake of a blocked request keeps its longer limit", ctx do
    opts = [wake_timeout_ms: 200, cold_wake_timeout_ms: 10_000] ++ ctx.opts
    owner = self()

    park = fn method, headers, wake ->
      WakeGate.handle_parked(method, headers, ctx.route, ctx.principal, wake, opts)
    end

    stalled = fn ->
      send(owner, :stalled)
      Process.sleep(:infinity)
    end

    blocked = Task.async(fn -> park.("POST", [], stalled) end)
    assert_receive :stalled

    wake = fn ->
      send(owner, {:waking, self()})
      receive do: (:finish -> :ok)
    end

    assert {:respond, 202, _, _} = park.("GET", @nav, wake)
    refute_received {:waking, _}
    assert {:respond, 503, _, "wake timeout"} = Task.await(blocked)
    assert_receive {:waking, worker}, 1_000
    send(worker, :finish)
    assert_eventually(fn -> park.("GET", @nav, wake) == {:ok, :awake} end)
  end

  defmodule WakeRuntime do
    def verify_caller("viewer", _),
      do: {:ok, %{TestSupport.principal("viewer", "client") | groups: ["ops"]}}

    def wake(_, _, _, opts) do
      send(opts[:owner], {:wake_timeout, opts[:timeout]})
      {:error, :unavailable}
    end
  end

  test "a parked route gives the runtime the wake timeout as its deadline", ctx do
    {:ok, _} = RouteSync.put_route(%{ctx.route | parked: true, route_epoch: 2}, ctx.opts)

    for {extra, runtime, want} <- [
          {[], [], 15_000},
          {[wake_timeout_ms: 1_234], [], 1_234},
          {[], [timeout: 777], 777}
        ] do
      opts = [runtime: {WakeRuntime, [owner: self()] ++ runtime}] ++ extra ++ ctx.opts
      assert {:deny, _} = ExtAuthz.check(request([@bearer], %{method: "POST"}), opts)
      assert_received {:wake_timeout, ^want}
    end

    open = %{ctx.route | parked: true, interstitial_enabled: false, route_epoch: 3}
    {:ok, _} = RouteSync.put_route(open, ctx.opts)
    opts = [runtime: {WakeRuntime, [owner: self()]}] ++ ctx.opts
    assert {:deny, %{status: 202}} = ExtAuthz.check(request([@bearer | @nav]), opts)
    assert_receive {:wake_timeout, 90_000}
  end

  defp assert_eventually(check, attempts \\ 100)
  defp assert_eventually(check, 0), do: assert(check.())

  defp assert_eventually(check, attempts) do
    unless check.() do
      Process.sleep(2)
      assert_eventually(check, attempts - 1)
    end
  end

  @tag caps: [
         max_parked_per_principal: 1,
         max_parked_per_route: 1,
         max_parked_bytes_per_principal: 20,
         max_parked_bytes_per_route: 10
       ]
  test "MESH-7 accounts by principal and route and releases capacity on completion", ctx do
    owner = self()

    wake = fn ->
      send(owner, {:started, self()})

      receive do
        :finish -> :ok
      end
    end

    run = fn headers, route, p, fun ->
      WakeGate.handle_parked("POST", headers, route, p, fun, ctx.opts)
    end

    assert {:respond, 429, _, "overloaded"} =
             run.([{"content-length", "11"}], ctx.route, ctx.principal, wake)

    task = Task.async(fn -> run.([{"content-length", "10"}], ctx.route, ctx.principal, wake) end)
    assert_receive {:started, worker}
    other = %{ctx.principal | actor_id: "other"}
    assert {:respond, 429, _, "overloaded"} = run.([], ctx.route, other, wake)

    assert {:respond, 429, _, "overloaded"} =
             run.([], %{ctx.route | route_id: @other}, ctx.principal, wake)

    send(worker, :finish)
    assert {:ok, :awake} = Task.await(task)
    assert {:ok, :awake} = run.([], ctx.route, ctx.principal, fn -> :ok end)

    assert {:respond, 503, _, "already handed off"} =
             WakeGate.handle_parked(
               "POST",
               [],
               ctx.route,
               ctx.principal,
               wake,
               WakeGate.mark_handed_off(ctx.opts)
             )

    refute_received {:started, _}
  end

  test "an upstream handoff prevents POST replay even after the route becomes warm", ctx do
    req = request([@bearer], %{method: "POST"}) |> WakeGate.mark_handed_off()
    assert {:deny, %{status: 503, body: "already handed off"}} = ExtAuthz.check(req, ctx.opts)
  end

  @tag caps: [max_parked_bytes_per_principal: 5]
  test "MESH-7 uses actual body bytes even when Content-Length is smaller", ctx do
    opts = [body_bytes: 6] ++ ctx.opts

    assert {:respond, 429, _, "overloaded"} =
             WakeGate.handle_parked(
               "POST",
               [{"content-length", "1"}],
               ctx.route,
               ctx.principal,
               fn -> :ok end,
               opts
             )
  end

  for kind <- [:route, :tenant, :principal] do
    @tag revoke: kind
    test "MESH-8 denies #{kind} tombstones before wake for bearer and cookie", ctx do
      {:ok, _} = RouteSync.put_route(%{ctx.route | parked: true, route_epoch: 2}, ctx.opts)

      {:ok, _} =
        case ctx.revoke do
          :route ->
            RouteSync.revoke_route("t", @id, ctx.opts)

          :tenant ->
            RouteSync.kill_tenant("t", ctx.opts)

          :principal ->
            RouteSync.revoke_principal("t", Principal.actor_uid(ctx.principal), ctx.opts)
        end

      for auth <- [@bearer, cookie(session(ctx))] do
        assert {:deny, %{status: 404}} = ExtAuthz.check(request([auth]), ctx.opts)
      end

      assert Stub.wakes(ctx.opts[:stub]) == []
    end
  end

  test "MESH-8 rechecks a principal tombstone received during wake", ctx do
    {:ok, _} = RouteSync.put_route(%{ctx.route | parked: true, route_epoch: 2}, ctx.opts)
    wake = fn -> RouteSync.revoke_principal("t", Principal.actor_uid(ctx.principal), ctx.opts) end

    assert {:deny, %{status: 404}} =
             ExtAuthz.check(request([@bearer]), [wake_fn: wake] ++ ctx.opts)
  end
end
