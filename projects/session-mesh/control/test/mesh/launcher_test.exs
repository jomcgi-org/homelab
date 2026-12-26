defmodule Mesh.LauncherTest do
  use ExUnit.Case, async: true
  alias Mesh.{Audit, Config, Policy, RateLease, Router, RouteSync, TestSupport}
  alias Mesh.Adapter.Stub
  alias Mesh.Ingress.{Launcher, LaunchPage, Login, WakeGate}

  @auth "auth.example.net"
  @uid "0f8fad5b-d9cb-469f-a165-70867728950e"
  @app_host "a-0f8fad5bd9cb469fa16570867728950e.apps.example.net"
  @app "https://#{@app_host}/.mesh/login"
  @url "https://#{@auth}/.mesh/launch"
  @route_id "0f8fad5bd9cb469fa16570867728950e"

  defmodule Adapter do
    @behaviour Mesh.Provisioner

    # An actor named warm runs already. Any other actor waits for the test.
    @impl true
    def ensure_actor(tenant, id, zone, opts) do
      send(opts[:owner], {:ensure, self(), {tenant, id, zone}, opts[:timeout]})

      if String.ends_with?(id, "/warm") do
        {:ok, %{actor_uid: opts[:uid], activation_id: "run", runtime_ref: "space/warm"}}
      else
        receive do: ({:reply, result} -> result)
      end
    end

    @impl true
    def suspend(_, _, _, _), do: {:ok, %{}}
  end

  setup tags do
    {:ok, config} =
      Config.validate(%{
        wedges: %{
          ingress: %{
            enabled: true,
            auth_host: @auth,
            sandbox_domain: "apps.example.net",
            launch_zones: tags[:launch_zones] || ["apps", "seen", "routed", "closed"]
          }
        },
        limits: %{wake_bulkhead_max: tags[:max] || 64},
        http: %{enabled: false}
      })

    adapter = {Adapter, [owner: self(), uid: tags[:uid] || @uid]}

    opts =
      Mesh.Supervisor.names(Module.concat(__MODULE__, tags.test)) ++
        [
          config: config,
          initial_policy: policy(1, [:discover, :route]),
          provisioner_adapter: adapter,
          proxy_port: nil,
          sink_fun: fn _ -> :ok end
        ]

    start_supervised!({Mesh.Supervisor, opts})
    %{opts: opts, user: TestSupport.principal("user", "client")}
  end

  defp policy(version, capabilities) do
    grants = [
      {"apps", capabilities},
      {"seen", [:discover]},
      {"routed", [:route]},
      # The policy allows it, but it is not a launch zone.
      {"unlisted", [:discover, :route]}
    ]

    rules = for {to, caps} <- grants, do: %{from_zone: "client", to_zone: to, capabilities: caps}
    %{version: version, tenants: %{"t" => %{rules: rules}}}
  end

  defp cookie(principal, opts, route \\ "__auth__") do
    {:ok, code} = Login.issue_handoff_code(principal, route, opts)
    {:ok, session} = Login.exchange_handoff_code(code, route, opts)
    {"cookie", "#{session.cookie_name}=#{session.cookie_value}"}
  end

  defp call(method, url, headers, opts, body \\ nil) do
    conn = Plug.Test.conn(method, url, body)

    Enum.reduce(headers, conn, fn {key, value}, conn ->
      Plug.Conn.put_req_header(conn, key, value)
    end)
    |> Router.call(opts)
  end

  defp post(ctx, fields, headers \\ []) do
    defaults = %{
      "content-type" => "application/x-www-form-urlencoded",
      "origin" => "https://#{@auth}",
      "sec-fetch-site" => "same-origin"
    }

    {name, value} = cookie(ctx.user, ctx.opts)
    headers = defaults |> Map.put(name, value) |> Map.merge(Map.new(headers))
    headers = for {key, value} <- headers, value != nil, do: {key, value}
    body = if is_binary(fields), do: fields, else: URI.encode_query(fields)
    call(:post, ctx[:url] || @url, headers, ctx.opts, body)
  end

  # The request waits a moment only, but the provisioner keeps its own limit.
  defp impatient(ctx), do: put_in(ctx.opts[:config].limits.wake_timeout_ms, 20)

  defp header(conn, name) do
    case Plug.Conn.get_resp_header(conn, name) do
      [value] -> value
      other -> other
    end
  end

  defp assert_redirect(conn, status, location) do
    assert conn.status == status
    assert header(conn, "location") == location
    assert header(conn, "cache-control") == "no-store"
    assert header(conn, "referrer-policy") == "no-referrer"
  end

  defp assert_page(conn, status) do
    assert conn.status == status
    assert header(conn, "content-type") == "text/html; charset=utf-8"

    assert header(conn, "content-security-policy") ==
             "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'"

    assert header(conn, "x-robots-tag") == "noindex"
    assert header(conn, "cache-control") == "no-store"
    # A no-referrer page would send its form with "Origin: null".
    assert header(conn, "referrer-policy") == "same-origin"
    conn.resp_body
  end

  defp assert_error_page(conn, status) do
    body = assert_page(conn, status)
    assert body =~ ~s(<a href="/.mesh/launch">)
    body
  end

  defp launch_cold(ctx, name \\ "cold") do
    conn = post(impatient(ctx), %{zone: "apps", name: name})
    "/.mesh/launch/status?id=" <> token = header(conn, "location")
    assert_redirect(conn, 303, "/.mesh/launch/status?id=" <> token)
    id = "apps/" <> name
    assert_receive {:ensure, worker, {"t", ^id, "apps"}, 90_000}
    {token, worker}
  end

  defp status(ctx, token, principal \\ nil) do
    call(:get, "#{@url}/status?id=#{token}", [cookie(principal || ctx.user, ctx.opts)], ctx.opts)
  end

  defp eventually(check, attempts \\ 200) do
    cond do
      result = check.() -> result
      attempts == 0 -> flunk("the condition did not become true")
      true -> Process.sleep(5) && eventually(check, attempts - 1)
    end
  end

  @tag launch_zones: []
  test "all paths answer 404 without launch zones, and the callback refuses the session", ctx do
    session = cookie(ctx.user, ctx.opts)
    assert call(:get, @url, [session], ctx.opts).status == 404
    assert call(:get, @url <> "/status?id=x", [session], ctx.opts).status == 404
    assert post(ctx, %{zone: "apps", name: "warm"}).status == 404
    refute_received {:ensure, _, _, _}

    {:ok, oauth} = Login.start_oauth("__auth__", "/.mesh/launch", ctx.opts)
    exchange = fn _, _, _ -> {:ok, ctx.user, oauth.nonce} end
    callback = "https://#{@auth}/.mesh/oauth/callback?code=c&state=#{oauth.state}"
    conn = call(:get, callback, [], [oidc_exchange: exchange] ++ ctx.opts)
    assert conn.status == 401
    assert header(conn, "set-cookie") == []
  end

  test "another host answers 404", ctx do
    id = String.duplicate("a", 32)

    for host <- ["a-#{id}.apps.example.net", "apps.example.net", "other.example.net"] do
      url = "https://#{host}/.mesh/launch"
      assert call(:get, url, [cookie(ctx.user, ctx.opts)], ctx.opts).status == 404
      assert call(:get, url <> "/status?id=x", [cookie(ctx.user, ctx.opts)], ctx.opts).status == 404
      other = Map.put(ctx, :url, url)
      headers = [{"origin", "https://#{host}"}]
      assert post(other, %{zone: "apps", name: "warm"}, headers).status == 404
    end

    refute_received {:ensure, _, _, _}
  end

  test "a signed-out browser goes through OIDC and gets a session for the auth host", ctx do
    foreign = cookie(ctx.user, ctx.opts, String.duplicate("a", 32))

    # A session of a sandbox host does not sign in to the launcher.
    for headers <- [[], [{"cookie", "__Host-mesh-session=forged"}], [foreign]] do
      conn = call(:get, @url, headers, ctx.opts)
      assert_redirect(conn, 302, header(conn, "location"))
      assert header(conn, "location") =~ "code_challenge="
    end

    login = call(:get, @url, [], ctx.opts)
    query = URI.decode_query(URI.parse(header(login, "location")).query)
    tx = oauth_tx(login)
    exchange = fn "provider", _, _ -> {:ok, ctx.user, query["nonce"]} end
    callback = "#{query["redirect_uri"]}?code=provider&state=#{query["state"]}"
    opts = [oidc_exchange: exchange] ++ ctx.opts
    conn = call(:get, callback, [{"cookie", tx}], opts)
    assert_redirect(conn, 303, "/.mesh/launch")

    assert ["__Host-mesh-session=" <> _ = set_cookie, cleared] = header(conn, "set-cookie")

    assert cleared ==
             "__Host-mesh-oauth-tx=; Path=/; Max-Age=0; Secure; HttpOnly; SameSite=Lax"

    assert call(:get, callback, [{"cookie", tx}], opts).status == 401

    session = {"cookie", hd(String.split(set_cookie, ";"))}
    assert_page(call(:get, @url, [session], ctx.opts), 200)

    # The cookie of a pending sign-in does not conflict with a session.
    {_, value} = session
    assert_page(call(:get, @url, [{"cookie", "#{tx}; #{value}"}], ctx.opts), 200)
    both = {"cookie", "#{value}; #{tx}; #{value}"}
    assert call(:get, @url, [both], ctx.opts).status == 302

    # The session is useless on a sandbox host.
    url = "https://#{@app_host}/.mesh/interstitial/confirm"
    origin = {"origin", "https://#{@app_host}"}
    assert call(:post, url, [session, origin], ctx.opts).status == 403
  end

  defp oauth_tx(login) do
    assert [pair, " Path=/", " Max-Age=120", " Secure", " HttpOnly", " SameSite=Lax"] =
             String.split(header(login, "set-cookie"), ";")

    assert pair =~ ~r/\A__Host-mesh-oauth-tx=[A-Za-z0-9_-]{43}\z/
    pair
  end

  test "a callback works only in the browser that started the sign-in", ctx do
    wrong = "__Host-mesh-oauth-tx=" <> String.duplicate("a", 43)

    for {cookies, status} <- [
          {fn _ -> [] end, 401},
          {fn _ -> [wrong] end, 401},
          {fn _ -> ["__Host-mesh-oauth-tx="] end, 401},
          {fn tx -> [tx, tx] end, 401},
          {fn tx -> [tx, wrong] end, 401},
          {fn tx -> [tx] end, 303}
        ] do
      login = call(:get, @url, [], ctx.opts)
      query = URI.decode_query(URI.parse(header(login, "location")).query)
      exchange = fn _, _, _ -> {:ok, ctx.user, query["nonce"]} end
      callback = "#{query["redirect_uri"]}?code=c&state=#{query["state"]}"
      headers = [{"cookie", Enum.join(cookies.(oauth_tx(login)), "; ")}]
      conn = call(:get, callback, headers, [oidc_exchange: exchange] ++ ctx.opts)
      assert conn.status == status
      if status == 401, do: assert(header(conn, "set-cookie") == [])
    end
  end

  test "the form lists only zones with discover and route", ctx do
    body = assert_page(call(:get, @url, [cookie(ctx.user, ctx.opts)], ctx.opts), 200)
    options = Regex.scan(~r/<option value="([^"]*)"/, body, capture: :all_but_first)
    assert options == [["apps"]]
    assert body =~ ~s(<form method="post" action="/.mesh/launch">)

    for other <- [TestSupport.principal("x", "stranger"), TestSupport.principal("x", "client", "t2")] do
      assert_error_page(call(:get, @url, [cookie(other, ctx.opts)], ctx.opts), 403)
    end
  end

  test "the form escapes a zone" do
    body = LaunchPage.form(["x\"><script>&"])
    assert body =~ ~s(<option value="x&quot;&gt;&lt;script&gt;&amp;">)
    refute body =~ "<script"
  end

  for kind <- [:principal, :tenant] do
    @tag kind: kind
    test "a deny of the #{kind} closes every launcher path", ctx do
      {token, _} = launch_cold(ctx)

      case ctx.kind do
        :principal -> RouteSync.revoke_principal("t", "uid-user", ctx.opts)
        :tenant -> RouteSync.kill_tenant("t", ctx.opts)
      end

      assert_error_page(call(:get, @url, [cookie(ctx.user, ctx.opts)], ctx.opts), 403)
      assert_error_page(post(ctx, %{zone: "apps", name: "warm"}), 403)
      assert_error_page(status(ctx, token), 403)
      refute_received {:ensure, _, _, _}
    end
  end

  defp put_route(ctx, change) do
    route = %{
      route_id: @route_id,
      tenant_id: "t",
      shard: "a",
      owner_zone: "apps",
      owner_actor_uid: @uid,
      activation_id: "run"
    }

    {:ok, _} = RouteSync.put_route(Map.merge(route, change), ctx.opts)
  end

  # Launch once with an immediate answer and once through the status page.
  defp launch_both(ctx) do
    {token, worker} = launch_cold(ctx)
    warm = post(ctx, %{zone: "apps", name: "warm"})
    send(worker, {:reply, {:ok, %{actor_uid: @uid, activation_id: "run", runtime_ref: "ref"}}})
    [warm, eventually(fn -> with %{status: 202} <- status(ctx, token), do: nil end)]
  end

  for {label, change, status} <- [
        {"of this user", %{allow_principals: ["user"]}, 303},
        {"of another tenant", %{tenant_id: "t2"}, 403},
        {"of another zone", %{owner_zone: "seen"}, 403},
        {"of another actor", %{owner_actor_uid: "other"}, 403},
        {"for other users", %{allow_principals: ["other"]}, 403}
      ] do
    @tag change: change, want: status
    test "a launch that finds a route #{label} answers #{status}", ctx do
      put_route(ctx, ctx.change)

      for conn <- launch_both(ctx) do
        if ctx.want == 303,
          do: assert_redirect(conn, 303, @app),
          else: assert_error_page(conn, 403)
      end
    end
  end

  test "a denied route refuses the redirect", ctx do
    put_route(ctx, %{})
    {:ok, _} = RouteSync.revoke_route("t", @route_id, ctx.opts)
    for conn <- launch_both(ctx), do: assert_error_page(conn, 403)
  end

  test "a deny that arrives during the launch refuses the redirect", ctx do
    {token, worker} = launch_cold(ctx)
    {:ok, _} = RouteSync.revoke_route("t", @route_id, ctx.opts)
    send(worker, {:reply, {:ok, %{actor_uid: @uid, activation_id: "run", runtime_ref: "ref"}}})
    conn = eventually(fn -> with %{status: 202} <- status(ctx, token), do: nil end)
    assert_error_page(conn, 403)
  end

  test "a launch asks a live runtime for the route of the app", ctx do
    ctx = %{ctx | opts: [runtime_fallback: true] ++ ctx.opts}
    warm = fn -> post(ctx, %{zone: "apps", name: "warm"}) end
    assert_error_page(warm.(), 503)

    url = "http://apps.example.svc:80"
    binding = %{actor_uid: @uid, activation_id: "run", runtime_ref: "ref"}
    route = %{tenant_id: "t", actor_uid: @uid, zone: "seen", endpoint: url, route_epoch: 1}
    endpoint = %{runtime_binding: binding, upstream_uri: url, parked: false}
    Stub.put_endpoint(ctx.opts[:stub], "t", @uid, endpoint)
    Stub.put_route(ctx.opts[:stub], "t", @route_id, route)
    assert_error_page(warm.(), 403)

    put_route(ctx, %{route_epoch: 2})
    assert_redirect(warm.(), 303, @app)
  end

  test "a warm launch redirects to the app at once and leaves an audit event", ctx do
    assert_redirect(post(ctx, %{zone: "apps", name: "warm"}), 303, @app)
    assert_received {:ensure, _, {"t", "apps/warm", "apps"}, 90_000}

    assert [%{actor_id: "user", tenant_id: "t", zone: "apps", name: "warm"}] =
             for(%{action: :launch} = e <- Audit.recent_events(ctx.opts[:audit_server]), do: e)

    # An older browser sends no Sec-Fetch-Site.
    conn = post(ctx, %{zone: "apps", name: "warm"}, [{"sec-fetch-site", nil}])
    assert_redirect(conn, 303, @app)
    assert_received {:ensure, _, _, _}

    state = :sys.get_state(ctx.opts[:ingress_launcher])
    assert state.jobs == %{} and :ets.info(state.table, :size) == 0
  end

  test "local development keeps the plain scheme", ctx do
    ctx = put_in(ctx.opts[:config].wedges.ingress.local_dev_only, true)
    ctx = Map.put(ctx, :url, "http://#{@auth}/.mesh/launch")
    conn = post(ctx, %{zone: "apps", name: "warm"}, [{"origin", "http://#{@auth}"}])
    assert_redirect(conn, 303, String.replace(@app, "https:", "http:"))
  end

  test "a cold launch shows a waiting page, then redirects", ctx do
    {token, worker} = launch_cold(ctx)
    conn = status(ctx, token)
    body = assert_page(conn, 202)
    assert header(conn, "refresh") == "2"
    assert body =~ "Starting cold…"

    binding = %{actor_uid: @uid, activation_id: "run", runtime_ref: "space/cold"}
    send(worker, {:reply, {:ok, binding}})
    conn = eventually(fn -> with %{status: 202} <- status(ctx, token), do: nil end)
    assert_redirect(conn, 303, @app)
    # A page reload gets the same answer.
    assert_redirect(status(ctx, token), 303, @app)
  end

  test "a failed launch gives a safe error page", ctx do
    {token, worker} = launch_cold(ctx)
    send(worker, {:reply, {:error, :unauthorized}})
    conn = eventually(fn -> with %{status: 202} <- status(ctx, token), do: nil end)
    refute assert_error_page(conn, 503) =~ "unauthorized"

    without = Keyword.put(ctx.opts, :provisioner, __MODULE__.Missing)
    conn = post(%{ctx | opts: without}, %{zone: "apps", name: "warm"})
    assert_error_page(conn, 503)
  end

  @tag uid: "not-a-uuid"
  test "a UID that fits no host name fails the launch", ctx do
    assert_error_page(post(ctx, %{zone: "apps", name: "warm"}), 503)
  end

  test "only the user of a launch can read it, and only while the policy allows it", ctx do
    {token, _} = launch_cold(ctx)
    [owner, _] = String.split(token, ".")

    for other <- [TestSupport.principal("other", "client"), TestSupport.principal("user", "client", "t2")] do
      assert_error_page(status(ctx, token, other), 404)
    end

    for bad <- ["", "x", owner <> "." <> String.duplicate("a", 43), String.duplicate("a", 87)] do
      assert_error_page(status(ctx, bad), 404)
    end

    assert_error_page(call(:get, @url <> "/status", [cookie(ctx.user, ctx.opts)], ctx.opts), 404)
    assert_error_page(call(:get, @url <> "/status?id[]=x", [cookie(ctx.user, ctx.opts)], ctx.opts), 404)
    assert_error_page(call(:get, "#{@url}/status?id=#{token}", [], ctx.opts), 401)
    assert_page(status(ctx, token), 202)

    for {version, capability} <- [{2, :discover}, {3, :route}] do
      {:ok, _} = Policy.reload(policy(version, [capability]), server: ctx.opts[:policy])
      assert_error_page(status(ctx, token), 403)
    end
  end

  test "a cross-site or signed-out form starts nothing", ctx do
    fields = %{zone: "apps", name: "warm"}

    for headers <- [
          [{"origin", nil}],
          [{"origin", "null"}],
          [{"origin", "https://evil.example"}],
          [{"origin", "http://#{@auth}"}],
          [{"origin", "https://#{@auth}:8443"}],
          [{"sec-fetch-site", "cross-site"}],
          [{"sec-fetch-site", "same-site"}],
          [{"sec-fetch-site", "none"}]
        ] do
      assert_error_page(post(ctx, fields, headers), 403)
    end

    sandbox = cookie(ctx.user, ctx.opts, String.duplicate("a", 32))

    for session <- [{"cookie", nil}, {"cookie", "__Host-mesh-session=forged"}, sandbox] do
      assert_error_page(post(ctx, fields, [session]), 401)
    end

    refute_received {:ensure, _, _, _}
    assert [] = for(%{action: :launch} = e <- Audit.recent_events(ctx.opts[:audit_server]), do: e)
  end

  test "an invalid zone, name or body starts nothing", ctx do
    for zone <- ["seen", "routed", "closed", "unlisted", "missing", "", "apps/x"] do
      assert_error_page(post(ctx, %{zone: zone, name: "warm"}), 403)
    end

    long = String.duplicate("a", 49)

    for name <- ["", "-a", "a-", "A", "a_b", "a/b", "a b", "warm\n", "é", "<b>", long] do
      assert_error_page(post(ctx, %{zone: "apps", name: name}), 400)
    end

    assert_error_page(post(ctx, "zone=apps"), 400)
    assert_error_page(post(ctx, "zone=apps&name[]=warm"), 400)
    assert_error_page(post(ctx, "zone[]=apps&name=warm"), 403)
    assert_error_page(post(ctx, "zone=apps&name=%zz"), 400)
    assert_error_page(post(ctx, "zone=apps&name=%ff"), 403)

    json = [{"content-type", "application/json"}]
    assert_error_page(post(ctx, ~s({"zone":"apps","name":"warm"}), json), 400)
    assert_error_page(post(ctx, "zone=apps&name=warm&x=" <> String.duplicate("a", 4_096)), 413)
    refute_received {:ensure, _, _, _}
    assert Launcher.valid_name?(String.duplicate("a", 48))
  end

  test "the request rate limit applies to the form", ctx do
    limited = %{ctx | opts: [rate_limit: 0] ++ ctx.opts}
    assert_error_page(post(limited, %{zone: "apps", name: "warm"}), 429)
    refute_received {:ensure, _, _, _}
  end

  @tag max: 1
  test "a full launcher answers 429 until a launch ends", ctx do
    {token, worker} = launch_cold(ctx)
    assert_error_page(post(ctx, %{zone: "apps", name: "warm"}), 429)
    send(worker, {:reply, {:error, :unavailable}})
    eventually(fn -> status(ctx, token).status == 503 end)
    assert_redirect(post(ctx, %{zone: "apps", name: "warm"}), 303, @app)
  end

  defp replica(ctx, extra \\ []) do
    ingress = ctx.opts[:config].wedges.ingress

    options =
      [config: ctx.opts[:config], auth_host: ingress.auth_host] ++
        [mesh_issuer: ingress.mesh_issuer, pg: ctx.opts[:pg]]

    pid = start_supervised!({Launcher, [name: nil] ++ extra ++ options}, id: make_ref())
    %{ctx | opts: Keyword.put(ctx.opts, :ingress_launcher, pid)}
  end

  test "one user cannot take all launch slots", ctx do
    for n <- 1..4, do: launch_cold(ctx, "cold#{n}")
    assert_error_page(post(ctx, %{zone: "apps", name: "warm"}), 429)
    refute_received {:ensure, _, _, _}
    other = %{ctx | user: TestSupport.principal("other", "client")}
    assert_redirect(post(other, %{zone: "apps", name: "warm"}), 303, @app)
  end

  test "ended launches cannot fill the memory of the launcher", ctx do
    small = replica(ctx, max_launch_entries: 1)
    {token, worker} = launch_cold(small)
    send(worker, {:reply, {:error, :unavailable}})
    eventually(fn -> status(small, token).status == 503 end)
    pid = small.opts[:ingress_launcher]
    assert :sys.get_state(pid).jobs == %{}
    assert_error_page(post(small, %{zone: "apps", name: "warm"}), 429)

    # An expired entry makes room before the next sweep.
    :sys.replace_state(pid, fn state ->
      :ets.update_element(state.table, token, {2, System.monotonic_time(:millisecond)})
      state
    end)

    assert_redirect(post(small, %{zone: "apps", name: "warm"}), 303, @app)
  end

  test "a launch takes one wake from the quota", ctx do
    config = ctx.opts[:config]
    config = put_in(config.extensions.rate_lease.enabled, true)
    quotas = [req_per_sec: 100, wake_per_sec: 1]

    lease =
      start_supervised!(
        {RateLease, name: nil, pg: __MODULE__.NoPG, clock: fn -> 0 end, initial_quotas: quotas}
      )

    gate = start_supervised!({WakeGate, name: nil, config: config, rate_lease: lease}, id: :limited)
    ctx = %{ctx | opts: Keyword.put(ctx.opts, :wake_gate, gate)}

    # A refused form takes nothing.
    assert_error_page(post(ctx, %{zone: "apps", name: "-"}), 400)
    assert_redirect(post(ctx, %{zone: "apps", name: "warm"}), 303, @app)
    assert_received {:ensure, _, _, _}
    assert_error_page(post(ctx, %{zone: "apps", name: "warm"}), 429)
    refute_received {:ensure, _, _, _}
  end

  test "each replica can serve the status of a launch on another one", ctx do
    {token, worker} = launch_cold(ctx)
    other = replica(ctx)
    assert_page(status(other, token), 202)
    send(worker, {:reply, {:ok, %{actor_uid: @uid, activation_id: "run", runtime_ref: "ref"}}})
    conn = eventually(fn -> with %{status: 202} <- status(other, token), do: nil end)
    assert_redirect(conn, 303, @app)
  end

  test "an expired launch frees its slot and its token", ctx do
    short = replica(ctx, launch_ttl_ms: 100)
    {token, _} = launch_cold(short)
    pid = short.opts[:ingress_launcher]
    eventually(fn -> :sys.get_state(pid).jobs == %{} end)
    assert_error_page(status(short, token), 404)
    assert :ets.info(:sys.get_state(pid).table, :size) == 0
  end
end
