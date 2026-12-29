defmodule Mesh.ReviewIngressFrontendsTest do
  use ExUnit.Case, async: true

  alias Mesh.{Config, DevIngress, Keys, RateLease, RouteSync, Router, StreamProxy, TestSupport}
  alias Mesh.Frontend.{ACP, Room}
  alias Mesh.Ingress.{ExtAuthz, Hostname, Login, WakeGate}

  defmodule Runtime do
    def verify_caller("valid", _), do: {:ok, Mesh.TestSupport.principal("reader", "client")}

    def wake(tenant, uid, activation, opts) do
      send(opts[:observer], {:waking, self(), tenant, uid, activation})

      receive do
        :resume -> {:ok, %{runtime_binding: %{actor_uid: uid, activation_id: activation <> "-next"}}}
      after
        5_000 -> {:error, :timeout}
      end
    end

    def resolve_endpoint(tenant, uid, opts) do
      send(opts[:observer], {:resolve, tenant, uid, opts[:activation_id], opts[:endpoint_name]})

      {:ok,
       %{
         runtime_binding: %{actor_uid: uid, activation_id: opts[:activation_id]},
         upstream_uri: opts[:upstream],
         parked: false
       }}
    end
  end

  defp sync(opts) do
    start_supervised!(
      {RouteSync,
       name: opts[:route_sync], route_table: opts[:route_table], pg: opts[:pg]}
    )
  end

  defp route do
    %{
      tenant_id: "t",
      route_id: Hostname.mint_route_id(),
      shard: "a",
      owner_actor_uid: "app",
      owner_zone: "reviewer",
      activation_id: "initial",
      endpoint_name: "web",
      upstream_url: "http://127.0.0.1:1",
      parked: true,
      interstitial_enabled: false
    }
  end

  defp eventually(check, attempts \\ 200)
  defp eventually(check, 0), do: assert(check.())

  defp eventually(check, attempts) do
    unless check.() do
      Process.sleep(5)
      eventually(check, attempts - 1)
    end
  end

  test "browser, upgrade and API share one wake and forward only to the resolved activation" do
    %{opts: opts} = TestSupport.mesh(__MODULE__.Storm)
    sync(opts)

    upstream =
      start_supervised!(
        {Bandit, plug: DevIngress.Sandbox, ip: {127, 0, 0, 1}, port: 0, startup_log: false}
      )

    {:ok, {_, port}} = ThousandIsland.listener_info(upstream)
    url = "http://127.0.0.1:#{port}"

    opts =
      Keyword.merge(opts,
        runtime: {Runtime, [observer: self(), upstream: url]},
        sandbox_domain: "mesh.localhost"
      )

    start_supervised!({WakeGate, name: opts[:wake_gate], wake_bulkhead_max: 1})
    start_supervised!({StreamProxy, Keyword.put(opts, :name, opts[:stream_proxy])})
    parked = Map.put(route(), :endpoint_verified_at_ms, System.system_time(:millisecond))
    {:ok, original} = RouteSync.put_route(parked, opts)

    for n <- 1..2 do
      {:ok, parked} = RouteSync.lookup_route(original.route_id, opts)
      old = parked.activation_id
      new = old <> "-next"

      request = %{
        host: parked.hostname,
        method: "GET",
        path: "/echo",
        headers: [{"x-mesh-authorization", "Bearer valid"}]
      }

      browser = %{request | headers: [{"accept", "text/html"} | request.headers]}
      assert {:deny, %{status: 202}} = ExtAuthz.check(browser, opts)
      assert_receive {:waking, worker, "t", "app", ^old}, 1_000

      tasks =
        for i <- 1..6 do
          Task.async(fn ->
            headers = if rem(i, 2) == 0, do: [{"upgrade", "websocket"}], else: []
            req = %{request | headers: headers ++ request.headers}
            assert {:allow, decision} = ExtAuthz.check(req, opts)
            assert decision.route.activation_id == new
            assert decision.route.upstream_url == url
            assert decision.route.route_epoch == parked.route_epoch + 1
            refute decision.route.parked
            conn = Plug.Test.conn(:get, "/echo")
            reply = StreamProxy.proxy_conn(conn, decision, opts)
            assert reply.status == 200
            assert Jason.decode!(reply.resp_body)["headers"]["x-mesh-target-activation-id"] == new
          end)
        end

      eventually(fn ->
        state = :sys.get_state(opts[:wake_gate])
        state.usage[{:route, original.route_id}] == {7, 0}
      end)

      send(worker, :resume)
      Task.await_many(tasks)
      assert_receive {:resolve, "t", "app", ^new, "web"}
      refute_received {:waking, _, _, _, _}
      assert {:allow, %{route: fresh}} = ExtAuthz.check(browser, opts)
      assert fresh.activation_id == new

      if n == 1 do
        {:ok, _} =
          RouteSync.put_route(
            %{fresh | route_epoch: fresh.route_epoch + 1, parked: true, upstream_url: original.upstream_url},
            opts
          )
      end
    end
  end

  test "a named route resolves only after authorization and fences stale wake responses" do
    %{opts: opts, a: viewer} = TestSupport.mesh(__MODULE__.Selector)
    sync(opts)
    start_supervised!({WakeGate, name: opts[:wake_gate]})
    grant = %{route() | upstream_url: nil, parked: false}
    {:ok, published} = RouteSync.put_route(grant, opts)
    endpoint = %{
      runtime_binding: %{actor_uid: "app", activation_id: "initial"},
      parked: false,
      upstream_uri: "https://app.example.net"
    }
    Mesh.Adapter.Stub.put_endpoint(opts[:stub], "t", "app", endpoint)
    request = %{host: published.hostname, method: "GET",
                headers: [{"x-mesh-authorization", "Bearer " <> viewer.actor_id}]}
    assert {:allow, %{route: live}} = ExtAuthz.check(request, opts)
    assert live.upstream_url == endpoint.upstream_uri

    {:ok, parked} = RouteSync.put_route(%{live | parked: true, route_epoch: 3}, opts)
    binding = %{actor_uid: "app", activation_id: "new"}
    wake = %{runtime_binding: binding}

    for bad <- [
          %{},
          %{runtime_binding: %{binding | actor_uid: "wrong"}},
          %{runtime_binding: %{binding | activation_id: ""}},
          Map.put(wake, :tenant_id, "other")
        ] do
      assert {:error, _} = RouteSync.refresh_wake(parked, bad, opts)
    end

    for bad <- [
          %{},
          endpoint,
          %{endpoint | runtime_binding: binding, upstream_uri: "file:///etc/passwd"},
          Map.merge(endpoint, %{runtime_binding: binding, parked: true}),
          Map.merge(endpoint, %{runtime_binding: binding, tenant_id: "other"})
        ] do
      Mesh.Adapter.Stub.put_endpoint(opts[:stub], "t", "app", bad)
      assert {:error, _} = RouteSync.refresh_wake(parked, wake, opts)
      assert {:ok, ^parked} = RouteSync.lookup_route(parked.route_id, opts)
    end

    Mesh.Adapter.Stub.put_endpoint(opts[:stub], "t", "app", %{endpoint | runtime_binding: binding})
    {:ok, newer} = RouteSync.put_route(%{parked | route_epoch: 4, allow_groups: ["private"]}, opts)
    assert {:error, :stale_route_epoch} = RouteSync.refresh_wake(parked, wake, opts)
    assert {:ok, ^newer} = RouteSync.lookup_route(parked.route_id, opts)
  end

  test "separate login replicas share one-use state, codes and signing keys" do
    pg = __MODULE__.LoginPG
    start_supervised!(%{id: :pg, start: {:pg, :start_link, [pg]}})
    key = {"shared", :crypto.strong_rand_bytes(32)}
    viewer = TestSupport.principal("viewer", "client")

    [a, b] =
      for id <- [:a, :b] do
        keys = start_supervised!({Keys, name: nil, mesh_jwt_key: key}, id: {:keys, id})

        login =
          start_supervised!(
            {Login, name: nil, keys_server: keys, pg: pg, auth_host: "auth.example.org"},
            id: {:login, id}
          )

        [ingress_login: login]
      end

    assert :ok = Login.confirm_interstitial("web", viewer.actor_id, a)
    assert Login.interstitial_confirmed?("web", viewer.actor_id, b)
    refute Login.interstitial_confirmed?("other", viewer.actor_id, b)
    assert :ok = Login.confirm_wake_click("web", viewer.actor_id, a)
    assert Login.wake_click_confirmed?("web", viewer.actor_id, b)
    refute Login.wake_click_confirmed?("web", viewer.actor_id, a)
    assert :ok = Login.confirm_wake_click("web", viewer.actor_id, b)

    takes =
      for opts <- [a, b] do
        Task.async(fn -> Login.wake_click_confirmed?("web", viewer.actor_id, opts) end)
      end

    assert Enum.count(Task.await_many(takes), & &1) == 1

    {:ok, oauth} = Login.start_oauth("web", "/", a)
    verifier = oauth.code_verifier

    exchange = fn "provider-code", ^verifier, "https://auth.example.org/.mesh/oauth/callback" ->
      {:ok, viewer, oauth.nonce}
    end

    callback = [oidc_exchange: exchange] ++ b
    assert {:ok, %{route_id: "web", code: code}} =
             Login.complete_oauth(oauth.state, "provider-code", callback)

    assert {:error, _} = Login.complete_oauth(oauth.state, "provider-code", callback)
    assert {:ok, session} = Login.exchange_handoff_code(code, "web", a)
    assert {:error, :invalid_code} = Login.exchange_handoff_code(code, "web", b)
    assert {:ok, verified} = Login.verify_cookie(session.cookie_value, "web", b)
    assert verified.actor_id == viewer.actor_id

    {:ok, next} = Login.start_oauth("web", "/", b)
    wrong = fn _, _, _ -> {:ok, viewer, "wrong-nonce"} end
    assert {:error, :invalid_callback} =
             Login.complete_oauth(next.state, "code", [oidc_exchange: wrong] ++ a)
    assert {:error, :invalid_code} = Login.consume_oauth_state(next.state, b)
  end

  defmodule Provider do
    def init(opts), do: opts

    def call(%{request_path: "/keys"} = conn, opts) do
      Plug.Conn.send_resp(conn, 200, Jason.encode!(opts[:jwks]))
    end

    def call(%{request_path: "/token"} = conn, opts) do
      {:ok, body, conn} = Plug.Conn.read_body(conn)
      send(opts[:observer], {:form, URI.decode_query(body)})
      token = Agent.get(opts[:token], & &1)
      Plug.Conn.send_resp(conn, 200, Jason.encode!(%{id_token: token}))
    end
  end

  test "configured OIDC uses PKCE, the pinned issuer and signed ID token claims" do
    env = "MESH_OIDC_TEST_#{System.unique_integer([:positive])}"
    System.put_env(env, "test-secret")
    on_exit(fn -> System.delete_env(env) end)
    keys = start_supervised!({Keys, name: nil})
    {kid, key} = Keys.current_key(:mesh_jwt, keys)
    token = start_supervised!({Agent, fn -> nil end})
    provider = {Provider, [observer: self(), jwks: Keys.jwks(:mesh_jwt, keys), token: token]}
    listener = start_supervised!({Bandit, plug: provider, ip: {127, 0, 0, 1}, port: 0, startup_log: false})
    {:ok, {_, port}} = ThousandIsland.listener_info(listener)
    issuer = "http://127.0.0.1:#{port}"

    ingress = %{
      enabled: true,
      local_dev_only: true,
      oidc_authorize_url: issuer <> "/authorize",
      oidc_token_url: issuer <> "/token",
      oidc_jwks_url: issuer <> "/keys",
      oidc_issuer: issuer,
      oidc_client_id: "mesh-client",
      oidc_client_secret_env: env
    }

    {:ok, config} = Config.validate(%{wedges: %{ingress: ingress}})
    opts = Mesh.Supervisor.names(__MODULE__.OIDC) ++ [config: config, port: 0, proxy_port: nil]
    start_supervised!({Mesh.Supervisor, opts})

    for fault <- [:none, :nonce, :issuer, :audience, :expired, :signature] do
      {:ok, oauth} = Login.start_oauth("web", "/", opts)
      assert String.starts_with?(oauth.redirect_url, issuer <> "/authorize?")
      query = URI.decode_query(URI.parse(oauth.redirect_url).query)
      assert query["scope"] == "openid" and query["client_id"] == "mesh-client"
      assert query["code_challenge"] == oauth.code_challenge

      now = System.system_time(:second)
      claims = %{
        "iss" => if(fault == :issuer, do: "other", else: issuer),
        "sub" => "viewer",
        "aud" => if(fault == :audience, do: "other", else: "mesh-client"),
        "iat" => now - 5,
        "exp" => if(fault == :expired, do: now - 1, else: now + 60),
        "nonce" => if(fault == :nonce, do: "other", else: oauth.nonce),
        "tenant_id" => "t",
        "zone" => "client",
        # The runtime alone says that a caller is a service.
        "groups" => ["mesh-zone:bridge", "ops", "mesh-zone:"]
      }

      signer = if fault == :signature, do: JOSE.JWK.generate_key({:okp, :Ed25519}), else: key
      header = %{"alg" => "EdDSA", "kid" => kid}
      {_, jwt} = JOSE.JWT.sign(signer, header, claims) |> JOSE.JWS.compact()
      Agent.update(token, fn _ -> jwt end)
      result = Login.complete_oauth(oauth.state, "provider-code", opts)
      assert_receive {:form, form}, 1_000
      assert form["code_verifier"] == oauth.code_verifier
      assert form["redirect_uri"] == "https://auth.localhost/.mesh/oauth/callback"
      assert form["client_secret"] == "test-secret"
      assert form["code"] == "provider-code"

      if fault == :none do
        assert {:ok, %{code: code, tenant_id: "t"}} = result
        assert {:ok, %{principal: %{actor_id: "viewer", groups: ["ops"]}}} =
                 Login.exchange_handoff_code(code, "web", opts)
      else
        assert {:error, :invalid_callback} = result
      end

      assert {:error, :invalid_code} = Login.consume_oauth_state(oauth.state, opts)
    end
  end

  test "no exchange function can put a caller in the group of a service" do
    keys = start_supervised!({Keys, name: nil})
    pg = __MODULE__.GroupsPG
    start_supervised!(%{id: :pg, start: {:pg, :start_link, [pg]}})
    login = start_supervised!({Login, name: nil, keys_server: keys, pg: pg})
    opts = [ingress_login: login]

    for {groups, kept} <- [
          {["mesh-zone:bridge"], []},
          {["a", "mesh-zone:bridge", "x-mesh-zone:b"], ["a", "x-mesh-zone:b"]},
          {[], []}
        ] do
      {:ok, oauth} = Login.start_oauth("web", "/", opts)
      viewer = %{TestSupport.principal("viewer", "client") | groups: groups}
      exchange = fn _, _, _ -> {:ok, viewer, oauth.nonce} end

      assert {:ok, %{code: code}} =
               Login.complete_oauth(oauth.state, "code", [oidc_exchange: exchange] ++ opts)

      assert {:ok, session} = Login.exchange_handoff_code(code, "web", opts)
      assert session.principal.groups == kept
      assert {:ok, %{groups: ^kept}} = Login.verify_cookie(session.cookie_value, "web", opts)
    end
  end

  test "only the auth host can redirect a verified callback to the stored route" do
    %{opts: opts, a: principal} = TestSupport.mesh(__MODULE__.Callback)
    sync(opts)
    host = "auth.example.net"
    {:ok, route} = RouteSync.put_route(route(), opts)
    config = opts[:config]
    config = put_in(config.wedges.ingress.enabled, true)
    config = put_in(config.wedges.ingress.auth_host, host)

    start_supervised!(
      {Login, name: opts[:ingress_login], keys_server: opts[:keys_server], auth_host: host}
    )

    {:ok, oauth} = Login.start_oauth(route.route_id, "/", opts)
    exchange = fn "provider", _, _ -> {:ok, principal, oauth.nonce} end
    opts = Keyword.merge(opts, config: config, oidc_exchange: exchange)
    path = "/.mesh/oauth/callback?state=#{oauth.state}&code=provider&route_id=forged"
    get = fn url -> Router.call(Plug.Test.conn(:get, url), opts) end
    assert get.("https://#{route.hostname}#{path}").status == 401
    assert %{status: 303} = callback = get.("https://#{host}#{path}")
    assert get.("https://#{host}#{path}").status == 401
    [location] = Plug.Conn.get_resp_header(callback, "location")
    assert String.starts_with?(location, "https://#{route.hostname}/.mesh/callback?code=")
    assert %{status: 303} = session = get.(location)
    assert [_] = Plug.Conn.get_resp_header(session, "set-cookie")
    assert get.(location).status == 401
  end

  test "OIDC callback, handoff and confirmation each resolve a cold runtime route" do
    pg = __MODULE__.ColdLoginPG
    start_supervised!(%{id: :pg, start: {:pg, :start_link, [pg]}})
    key = {"shared", :crypto.strong_rand_bytes(32)}
    stub = start_supervised!({Mesh.Adapter.Stub, []})
    config = put_in(Config.default().wedges.ingress.enabled, true)
    ingress = config.wedges.ingress
    id = Hostname.mint_route_id()
    {:ok, host} = Hostname.format_host("b2", id, ingress.sandbox_domain)
    viewer = TestSupport.principal("reader", "client", "team")

    Mesh.Adapter.Stub.put_route(stub, "team", id, %{
      tenant_id: "team", actor_uid: "web", endpoint: "http://web.team.svc:80", route_epoch: 1
    })

    Mesh.Adapter.Stub.put_endpoint(stub, "team", "web", %{
      runtime_binding: %{actor_uid: "web", activation_id: "one"}, upstream_uri: "", parked: false
    })

    # Share login owners through :pg, but keep all three route tables independent.
    [a, b, c] =
      for table <- [__MODULE__.ColdA, __MODULE__.ColdB, __MODULE__.ColdC] do
        keys = start_supervised!({Keys, name: nil, mesh_jwt_key: key}, id: {:keys, table})
        login =
          start_supervised!(
            {Login, name: nil, pg: pg, keys_server: keys, auth_host: ingress.auth_host},
            id: {:login, table}
          )

        sync =
          start_supervised!(
            {RouteSync, name: nil, route_table: table, pg: __MODULE__.NoPG,
             sandbox_domain: ingress.sandbox_domain},
            id: table
          )

        [config: config, ingress_login: login, route_sync: sync, route_table: table,
         shard: "b2", runtime_fallback: true, stub: stub]
      end

    get = fn url, opts -> Router.call(Plug.Test.conn(:get, url), opts) end
    assert %{status: 302} = login = get.("https://#{host}/.mesh/login", a)
    [authorize] = Plug.Conn.get_resp_header(login, "location")
    query = URI.decode_query(URI.parse(authorize).query)
    exchange = fn "provider", verifier, redirect ->
      assert redirect == query["redirect_uri"]
      assert Base.url_encode64(:crypto.hash(:sha256, verifier), padding: false) ==
               query["code_challenge"]
      {:ok, viewer, query["nonce"]}
    end

    callback = query["redirect_uri"] <> "?state=#{query["state"]}&code=provider&tenant_id=forged"
    assert [] = RouteSync.list_routes(b)
    assert %{status: 303} = handoff = get.(callback, [oidc_exchange: exchange] ++ b)
    [location] = Plug.Conn.get_resp_header(handoff, "location")
    assert String.starts_with?(location, "https://#{host}/.mesh/callback?code=")
    assert [] = RouteSync.list_routes(a)
    assert %{status: 303} = session = get.(location, a)
    assert get.(location, b).status == 401
    [cookie] = Plug.Conn.get_resp_header(session, "set-cookie")

    assert [] = RouteSync.list_routes(c)
    confirmation =
      Plug.Test.conn(:post, "https://#{host}/.mesh/interstitial/confirm")
      |> Plug.Conn.put_req_header("cookie", hd(String.split(cookie, ";")))
      |> Plug.Conn.put_req_header("origin", "https://#{host}")
      |> Router.call(c)

    assert confirmation.status == 303
    assert Login.interstitial_confirmed?(id, viewer.actor_id, b)
    for opts <- [a, b, c] do
      assert [%{hostname: ^host, tenant_id: "team"}] = RouteSync.list_routes(opts)
    end
  end

  @tag :tmp_dir
  test "restore persists a higher epoch before a surviving peer adopts the grant", %{tmp_dir: dir} do
    store = start_supervised!({Mesh.Store.Route, name: nil, backend: :disk, data_dir: dir})
    opts = [route_table: __MODULE__.Saved, pg: __MODULE__.NoPG, route_store: store, name: nil]
    old = start_supervised!({RouteSync, opts}, id: :old)
    {:ok, previous} = RouteSync.put_route(route(), route_sync: old)
    stop_supervised!(:old)

    peer_opts = [route_table: __MODULE__.Survivor, pg: __MODULE__.NoPG, name: nil]
    peer = start_supervised!({RouteSync, peer_opts}, id: :survivor)
    adopt = fn route ->
      RouteSync.merge_remote_snapshot(route.owner_incarnation, route.seq, [route], [],
        route_sync: peer
      )
    end

    :ok = adopt.(previous)
    start_supervised!({RouteSync, opts}, id: :restored)
    {:ok, fresh} = RouteSync.lookup_route(previous.route_id, opts)
    assert fresh.route_epoch == previous.route_epoch + 1
    assert fresh.owner_incarnation != previous.owner_incarnation
    assert {:ok, %{routes: [persisted]}} = Mesh.Store.Route.load_all(server: store)
    assert persisted.route_epoch == fresh.route_epoch
    assert persisted.owner_incarnation == fresh.owner_incarnation
    :ok = adopt.(fresh)
    assert {:ok, ^fresh} = RouteSync.lookup_route(fresh.route_id, peer_opts)
  end

  test "unknown ACP actors cannot borrow a caller-selected zone or return a different binding" do
    %{opts: opts, a: caller} = TestSupport.mesh(__MODULE__.ACP)
    sync(opts)

    provisioner =
      start_supervised!(
        {Mesh.Provisioner, name: nil, adapter: __MODULE__, adapter_opts: [observer: self()]}
      )

    resolver = fn
      "t", "restricted" -> {:ok, %{tenant_id: "t", actor_uid: "restricted", zone: "private"}}
      "t", "app" -> {:ok, %{tenant_id: "t", actor_uid: "app", zone: "reviewer"}}
      _, _ -> {:error, :not_found}
    end

    start_supervised!(
      {ACP, name: opts[:acp], policy_table: opts[:table], route_sync: opts[:route_sync],
       route_table: opts[:route_table], provisioner: provisioner, actor_resolver: resolver}
    )

    opts = Keyword.merge(opts, route_id: "unknown", target_zone: "reviewer")
    for uid <- ["restricted", "missing"] do
      assert {:error, :not_found} = ACP.open_thread(caller, uid, opts)
    end

    refute_received {:provision, _}
    assert {:error, :not_found} = ACP.open_thread(caller, "app", opts)
    assert_receive {:provision, "app"}
  end

  def ensure_actor(_, uid, _, opts) do
    send(opts[:observer], {:provision, uid})
    {:ok, %{actor_uid: "different", activation_id: "new", runtime_ref: "test"}}
  end

  test "room names are tenant-local and membership never exposes credentials or processes" do
    %{opts: opts, a: viewer, b: owner, foreign: foreign, admin: admin} =
      TestSupport.mesh(__MODULE__.Rooms)

    sync(opts)
    start_supervised!(
      {Room, name: opts[:room], route_sync: opts[:route_sync], route_table: opts[:route_table],
       policy_table: opts[:table]}
    )

    for principal <- [owner, foreign] do
      assert {:ok, _} = Room.create_room(principal, "same", opts)
    end

    assert {:ok, _} = Room.join(viewer, "same", self(), opts)
    assert Room.members(foreign, "same", opts) == []
    assert Room.members(TestSupport.principal("stranger", "client"), "same", opts) == []
    assert [%{actor_id: "a", actor_uid: "uid-a", zone: "client"}] ==
             Room.members(owner, "same", opts)

    expired = %{viewer | expires_at: DateTime.add(DateTime.utc_now(), -1, :second)}
    assert Room.members(expired, "same", opts) == []
    assert {:error, :not_found} = Room.leave(expired, "same", self(), opts)
    assert {:error, :not_found} = Room.leave(foreign, "same", self(), opts)
    stranger = TestSupport.principal("stranger", "client")
    assert {:error, :not_found} = Room.leave(stranger, "same", self(), opts)
    assert :ok = Room.leave(admin, "same", self(), opts)
    assert [] == Room.members(owner, "same", opts)
  end

  test "listener defaults, production host and DSN redaction" do
    ingress = %{enabled: true, auth_host: "auth.example.net"}
    for host <- ["auth.localhost", "AUTH.LOCALHOST", "localhost", "127.0.0.1", "bad/domain"] do
      assert {:error, _} = Config.validate(%{wedges: %{ingress: %{ingress | auth_host: host}}})
    end

    dsn = "postgres://user:secret@db.example.net/mesh"
    store = %{backend: :postgres, dsn: dsn}

    {:ok, config} =
      Config.validate(%{
        wedges: %{ingress: ingress},
        adapters: %{mailbox_store: store, route_store: store}
      })

    assert config.wedges.ingress.proxy_port == 4001
    {:ok, {_, children}} = Mesh.Supervisor.init(config: config)
    refute inspect(children, limit: :infinity) =~ dsn
    proxy = Enum.find(children, &(&1.id == :mesh_stream_proxy))
    assert inspect(proxy.start) =~ "4001"
    assert inspect(proxy.start) =~ "{127, 0, 0, 1}"
    mailbox = Enum.find(children, &(&1.id == Mesh.Store.Mailbox))
    {_, _, [mailbox_opts]} = mailbox.start
    assert mailbox_opts[:dsn_fn].() == dsn
    extensions = Enum.find(children, &(&1.id == Mesh.OptInSup))
    {_, _, [_, {:extensions, _, route_opts}, _]} = extensions.start
    assert route_opts[:dsn_fn].() == dsn

    for disabled <- [
          put_in(config.http.enabled, false),
          put_in(config.wedges.ingress.proxy_port, nil)
        ] do
      assert {:ok, _} = Config.validate(disabled)
      {:ok, {_, children}} = Mesh.Supervisor.init(config: disabled)
      refute Enum.any?(children, &(&1.id == :mesh_stream_proxy))
    end
  end

  test "meter holder is opaque and the configured bucket reaches the broker" do
    config = put_in(Config.default().extensions.meter.enabled, true)
    {:ok, {_, children}} = Mesh.OptInSup.init(config: config)
    meter = Enum.find(children, &(&1.id == :meter))
    {_, _, [[_, {Mesh.Meter.Broker, broker}], _]} = meter.start
    assert broker[:holder_id] =~ ~r/\A[A-Za-z0-9_.-]+\z/
    assert broker[:bucket_pct] == config.extensions.meter.bucket_pct
  end

  test "drain readiness and authenticated explain use the live mesh" do
    %{opts: opts} = TestSupport.mesh(__MODULE__.Control)
    ready = fn -> Router.call(Plug.Test.conn(:get, "/readyz"), opts).status end
    assert ready.() == 200
    assert :ok = Mesh.Cluster.set_draining(true, opts[:cluster])
    assert ready.() == 503
    assert :ok = Mesh.Cluster.set_draining(false, opts[:cluster])

    explain = fn token ->
      body = Jason.encode!(%{tenant: "t", source: "zone:client", target: "zone:reviewer"})

      Plug.Test.conn(:post, "/explain", body)
      |> Plug.Conn.put_req_header("x-mesh-authorization", "Bearer " <> token)
      |> Router.call(opts)
    end

    assert explain.("unknown").status == 401
    assert explain.("a").status == 403
    assert %{status: 200, resp_body: body} = explain.("admin")
    assert Jason.decode!(body)["decisions"]["route"]["decision"] == "allow"
  end

  test "only loopback Envoy ext_authz requests can select the external rate bucket" do
    config = put_in(Config.default().wedges.ingress.enabled, true)
    gate = start_supervised!({WakeGate, name: nil, rate_limit: 1, rate_window_ms: 60_000})
    opts = [wake_gate: gate, config: config]

    request = fn ip, peer, forwarded ->
      conn = Plug.Test.conn(:get, "/.mesh/ext_authz/echo")

      %{conn | remote_ip: ip}
      |> Plug.Conn.put_req_header("x-envoy-external-address", peer)
      |> Plug.Conn.put_req_header("x-forwarded-for", forwarded)
      |> Router.call(opts)
      |> Map.fetch!(:status)
    end

    assert request.({127, 0, 0, 1}, "192.0.2.1", "x") == 401
    assert request.({127, 0, 0, 1}, "192.0.2.2", "x") == 401
    assert request.({127, 0, 0, 1}, "192.0.2.1", "y") == 429
    assert request.({192, 0, 2, 3}, "192.0.2.4", "x") == 401
    assert request.({192, 0, 2, 3}, "192.0.2.5", "y") == 429
  end

  test "request and distinct wake quotas fail closed without a lease" do
    config = put_in(Config.default().extensions.rate_lease.enabled, true)
    lease = start_supervised!({RateLease, name: nil, clock: fn -> 0 end})
    gate = start_supervised!({WakeGate, name: nil, config: config, rate_lease: lease})
    opts = [wake_gate: gate, rate_lease: lease]
    refute WakeGate.admit?(:first, opts)
    :ok = RateLease.configure_quota(:req_per_sec, 1, opts)
    :ok = RateLease.configure_quota(:wake_per_sec, 1, opts)
    assert WakeGate.admit?(:first, opts)
    refute WakeGate.admit?(:other, opts)
    caller = TestSupport.principal("a", "client")
    assert {:ok, :awake} = WakeGate.handle_parked("GET", [], route(), caller, fn -> :ok end, opts)
    other = %{route() | owner_actor_uid: "other"}
    assert {:respond, 429, _, _} =
             WakeGate.handle_parked("GET", [], other, caller, fn -> :ok end, opts)
  end

  test "planned retirement fences the writer and keeps the last proxy leased" do
    %{opts: opts} = TestSupport.mesh(__MODULE__.ScaleDown)
    opts = Keyword.merge(opts, lease_ttl_ms: 300, auto_renew: true)
    a = start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])})
    b =
      start_supervised!(
        {RouteSync, name: nil, route_table: __MODULE__.Retiring, node_incarnation: "b",
         pg: opts[:pg], lease_ttl_ms: 300},
        id: :retiring
      )

    eventually(fn -> is_integer(:sys.get_state(a).peer_contacts[b]) end)
    proxy = start_supervised!({StreamProxy, Keyword.put(opts, :name, opts[:stream_proxy])})
    {:ok, live} = RouteSync.put_route(%{route() | parked: false, endpoint_name: nil}, opts)
    {:ok, stream} = GenServer.call(proxy, {:open, live, TestSupport.principal("a", "client")})
    {:ok, _} = RouteSync.revoke_principal("t", "blocked", route_sync: b)
    assert :ok = RouteSync.retire_peer(b, opts)
    assert {:error, :retired} = RouteSync.put_route(route(), route_sync: b)
    eventually(fn -> :sys.get_state(a).peer_contacts == %{} end)
    stop_supervised!(:retiring)
    assert RouteSync.revoked?("t", live.route_id, "blocked", opts)

    late = route()
    :ok = RouteSync.merge_remote_snapshot("b", 99, [late], [], opts)
    assert {:error, :not_found} = RouteSync.lookup_route(late.route_id, opts)
    first_deadline = :sys.get_state(proxy).deadline
    eventually(fn -> System.monotonic_time(:millisecond) > first_deadline end)
    assert StreamProxy.lease_valid?(proxy)
    assert StreamProxy.active_stream_count(proxy) == 1
    assert :ok = GenServer.call(proxy, {:close, stream})
  end

  test "a restarted replica requires all three configured authorities after a partition" do
    %{opts: opts} = TestSupport.mesh(__MODULE__.RestartPartition)
    opts =
      Keyword.merge(opts,
        lease_ttl_ms: 300,
        auto_renew: true,
        expected_peers: ["a", "b", "c"],
        node_incarnation: "a"
      )

    spec = {RouteSync, Keyword.put(opts, :name, opts[:route_sync])}
    a = start_supervised!(spec)

    [b, c] =
      for {id, table} <- [{"b", __MODULE__.RestartB}, {"c", __MODULE__.RestartC}] do
        start_supervised!(
          {RouteSync, name: nil, route_table: table, node_incarnation: id,
           pg: opts[:pg], lease_ttl_ms: 300},
          id: table
        )
      end

    eventually(fn ->
      contacts = :sys.get_state(a).peer_contacts
      is_integer(contacts["b"]) and is_integer(contacts["c"])
    end)

    :ok = :pg.leave(opts[:pg], {RouteSync, :owners}, c)
    stop_supervised!(RouteSync)
    restarted = start_supervised!(spec)
    proxy = start_supervised!({StreamProxy, Keyword.put(opts, :name, opts[:stream_proxy])})
    eventually(fn -> is_integer(:sys.get_state(restarted).peer_contacts["b"]) end)
    assert :sys.get_state(restarted).peers[b] == "b"
    assert %{"c" => nil} = :sys.get_state(restarted).peer_contacts
    refute StreamProxy.lease_valid?(proxy)
    assert :expired = StreamProxy.renew_lease(proxy)

    :ok = :pg.join(opts[:pg], {RouteSync, :owners}, c)
    eventually(fn -> StreamProxy.lease_valid?(proxy) end)
  end

  test "A and B cannot renew A's stream after isolated C revokes its route" do
    %{opts: opts} = TestSupport.mesh(__MODULE__.Partial)
    opts = Keyword.merge(opts, lease_ttl_ms: 400, auto_renew: true)
    a = start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])})

    [b, c] =
      for table <- [__MODULE__.B, __MODULE__.C] do
        start_supervised!(
          {RouteSync, name: nil, route_table: table, pg: opts[:pg], lease_ttl_ms: 400},
          id: table
        )
      end

    {:ok, live} = RouteSync.put_route(%{route() | parked: false, endpoint_name: nil}, opts)
    eventually(fn ->
      state = :sys.get_state(a)
      is_integer(state.peer_contacts[b]) and is_integer(state.peer_contacts[c]) and
        match?({:ok, _}, RouteSync.lookup_route(live.route_id, route_table: __MODULE__.C))
    end)

    proxy = start_supervised!({StreamProxy, Keyword.put(opts, :name, opts[:stream_proxy])})
    test = self()

    {pid, ref} =
      spawn_monitor(fn ->
        {:ok, _} = GenServer.call(proxy, {:open, live, TestSupport.principal("a", "client")})
        send(test, :opened)
        Process.sleep(:infinity)
      end)

    assert_receive :opened, 1_000
    # Simulate the two directions of the partition between local replicas.
    :ok = :pg.leave(opts[:pg], {RouteSync, :owners}, c)
    eventually(fn -> not Map.has_key?(:sys.get_state(a).peers, c) and
                       not Map.has_key?(:sys.get_state(b).peers, c) end)
    :sys.replace_state(c, &%{&1 | peers: %{}, pulls: %{}})
    {:ok, _} = RouteSync.revoke_route("t", live.route_id, route_sync: c)
    assert {:ok, ^live} = RouteSync.lookup_route(live.route_id, opts)
    last = RouteSync.authority_time(opts)
    eventually(fn -> :sys.get_state(a).peer_contacts[b] > last end)
    assert_receive {:DOWN, ^ref, :process, ^pid, :killed}, 1_500
    refute StreamProxy.lease_valid?(proxy)
    assert :expired = StreamProxy.renew_lease(proxy)
    assert {:ok, ^live} = RouteSync.lookup_route(live.route_id, opts)
  end

  test "an isolated route owner cannot renew itself after a peer disappears" do
    %{opts: opts} = TestSupport.mesh(__MODULE__.Partition)
    opts = Keyword.merge(opts, lease_ttl_ms: 300, auto_renew: true)
    sync = start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])})

    peer =
      start_supervised!(
        {RouteSync, name: nil, route_table: __MODULE__.Peer, pg: opts[:pg], lease_ttl_ms: 300},
        id: :peer
      )

    eventually(fn -> is_binary(:sys.get_state(sync).peers[peer]) end)
    proxy = start_supervised!({StreamProxy, Keyword.put(opts, :name, opts[:stream_proxy])})
    assert StreamProxy.lease_valid?(proxy)
    {:ok, live} = RouteSync.put_route(%{route() | parked: false}, opts)
    principal = TestSupport.principal("viewer", "client")
    test = self()

    {pid, ref} =
      spawn_monitor(fn ->
        {:ok, _} = GenServer.call(proxy, {:open, live, principal})
        send(test, :opened)
        Process.sleep(:infinity)
      end)

    assert_receive :opened, 1_000
    stop_supervised!(:peer)
    assert_receive {:DOWN, ^ref, :process, ^pid, :killed}, 1_500
    refute StreamProxy.lease_valid?(proxy)
    assert :expired = StreamProxy.renew_lease(proxy)
    assert :expired = GenServer.call(proxy, {:open, live, principal})
  end

  test "cold browser callback rejects a forged shard instead of adopting request host shard" do
    %{opts: opts} = TestSupport.mesh(__MODULE__.ColdShard)

    ingress_config =
      opts[:config]
      |> put_in([Access.key!(:wedges), :ingress, :enabled], true)
      |> put_in([Access.key!(:wedges), :ingress, :sandbox_domain], "apps.example.net")
      |> put_in([Access.key!(:wedges), :ingress, :auth_host], "auth.example.net")

    opts =
      Keyword.merge(opts,
        config: ingress_config,
        sandbox_domain: "apps.example.net",
        runtime_fallback: true
      )

    start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])})
    start_supervised!({Login, name: opts[:ingress_login], auth_host: "auth.example.net", keys_server: opts[:keys_server], pg: opts[:pg]})

    route_id = Hostname.mint_route_id()
    Mesh.Adapter.Stub.put_route(opts[:stub], "t", route_id, %{
      tenant_id: "t",
      actor_uid: "uid-b",
      zone: "reviewer",
      endpoint: "web",
      route_epoch: 1
    })
    Mesh.Adapter.Stub.put_endpoint(opts[:stub], "t", "uid-b", %{
      runtime_binding: %{actor_uid: "uid-b", activation_id: "act-1"},
      upstream_uri: "http://127.0.0.1:9999",
      parked: false
    })

    viewer = TestSupport.principal("viewer", "client")
    {:ok, forged_code} = Login.issue_handoff_code(viewer, route_id, opts)

    # With no explicit :shard option, browser_route must use the trusted default
    # "a" rather than adopting the request host's forged shard "evil".
    {:ok, forged_host} = Hostname.format_host("evil", route_id, "apps.example.net")
    forged =
      Plug.Test.conn(:get, "/.mesh/callback?code=#{forged_code}")
      |> Map.put(:host, forged_host)
      |> Router.call(opts)

    assert forged.status == 401

    {:ok, valid_code} = Login.issue_handoff_code(viewer, route_id, opts)
    {:ok, valid_host} = Hostname.format_host("a", route_id, "apps.example.net")
    valid =
      Plug.Test.conn(:get, "/.mesh/callback?code=#{valid_code}")
      |> Map.put(:host, valid_host)
      |> Router.call(opts)

    assert valid.status == 303
    assert Plug.Conn.get_resp_header(valid, "set-cookie") != []
  end
end

defmodule Mesh.ReviewKernelPeersTest do
  use ExUnit.Case, async: false

  alias Mesh.{RouteSync, StreamProxy, TestSupport}

  test "RouteSync seeds authority peers from kernel sync_nodes_optional on restart" do
    previous = :application.get_env(:kernel, :sync_nodes_optional)
    on_exit(fn ->
      case previous do
        {:ok, value} -> :application.set_env(:kernel, :sync_nodes_optional, value)
        :undefined -> :application.unset_env(:kernel, :sync_nodes_optional)
      end
    end)

    :application.set_env(:kernel, :sync_nodes_optional, [node(), :"peer_b@host", :"peer_c@host"])
    %{opts: opts} = TestSupport.mesh(__MODULE__.KernelPeers)
    opts = Keyword.merge(opts, lease_ttl_ms: 300)
    sync = start_supervised!({RouteSync, Keyword.put(opts, :name, opts[:route_sync])})
    state = :sys.get_state(sync)
    assert Map.has_key?(state.peer_contacts, "peer_b@host")
    assert Map.has_key?(state.peer_contacts, "peer_c@host")
    proxy = start_supervised!({StreamProxy, Keyword.put(opts, :name, opts[:stream_proxy])})
    refute StreamProxy.lease_valid?(proxy)
  end
end
