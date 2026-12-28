defmodule Mesh.NamedRoutesIngressTest do
  use ExUnit.Case, async: true
  import Mesh.TestSupport, only: [policy: 0, principal: 2, principal: 3, rpc: 2]
  alias Mesh.{Adapter.Stub, Audit, CLI, Config, DevIngress, Router, RouteSync, SessionSup, StreamProxy}
  alias Mesh.Ingress.Login

  @domain "mesh.localhost"
  @auth "auth.localhost"
  @enabled %{
    route_id_format: :words,
    named_routes: %{enabled: true, claim_zones: ["reviewer"], reserved_aliases: ["billing-ui"]}
  }

  setup tags do
    ingress = Map.merge(%{enabled: true, local_dev_only: true}, tags[:ingress] || @enabled)
    {:ok, config} = Config.validate(%{wedges: %{ingress: ingress}})

    opts =
      Mesh.Supervisor.names(__MODULE__) ++
        [
          config: config,
          initial_policy: policy(),
          port: 0,
          proxy_port: 0,
          sink_fun: fn _ -> :ok end
        ]

    sup = start_supervised!({Mesh.Supervisor, opts})
    start_supervised!({Finch, name: __MODULE__.Client})

    upstream =
      start_supervised!(
        {Bandit, plug: DevIngress.Sandbox, ip: {127, 0, 0, 1}, port: 0, startup_log: false}
      )

    # "a" is a viewer. "b" and "c" own sandboxes in a claim zone.
    callers = [
      principal("a", "client"),
      principal("b", "reviewer"),
      principal("c", "reviewer"),
      principal("admin", "admin"),
      principal("foreign", "admin", "other")
    ]

    for caller <- callers, do: Stub.put_token(opts[:stub], caller.actor_id, caller)
    for id <- ~w(b c admin), do: serve(opts, id, "first", url(upstream))
    for {id, zone} <- [b: "reviewer", c: "reviewer", admin: "admin"], do: actor(opts, "uid-#{id}", zone)

    {_, control, _, _} =
      Enum.find(Supervisor.which_children(sup), &match?({{Bandit, _}, _, _, _}, &1))

    %{opts: opts, url: url(control), upstream: url(upstream)}
  end

  defp url(listener) do
    {:ok, {_, port}} = ThousandIsland.listener_info(listener)
    "http://127.0.0.1:#{port}"
  end

  # The runtime knows an actor by its canonical route.
  defp actor(opts, uid, zone, id \\ nil) do
    route = %{tenant_id: "t", actor_uid: uid, zone: zone}
    Stub.put_route(opts[:stub], "t", id || String.replace(uid, "-", ""), route)
  end

  defp serve(opts, id, activation, url) do
    Stub.put_endpoint(opts[:stub], "t", "uid-" <> id, %{
      runtime_binding: %{actor_uid: "uid-" <> id, activation_id: activation},
      upstream_uri: url,
      parked: false
    })
  end

  defp http(ctx, method, path, headers, body \\ nil) do
    response = Finch.build(method, ctx.url <> path, headers, body) |> Finch.request!(__MODULE__.Client)
    {response.status, response.body}
  end

  defp bearer(token), do: {"x-mesh-authorization", "Bearer " <> token}

  defp tool(ctx, token, name, args \\ %{}) do
    {status, body} = http(ctx, :post, "/mcp", [bearer(token)], Jason.encode!(rpc(name, args)))

    case Jason.decode!(body) do
      %{"result" => %{"structuredContent" => content}} -> {status, content}
      %{"error" => %{"code" => code, "message" => message}} -> {status, code, message}
    end
  end

  defp expose(ctx, token, args \\ %{}) do
    {200, _} = tool(ctx, token, "attach")
    tool(ctx, token, "expose", Map.put_new(args, :endpoint, "web"))
  end

  defp api(ctx, method, path, token, body \\ nil) do
    headers = if token, do: [bearer(token)], else: []
    {status, body} = http(ctx, method, path, headers, body && Jason.encode!(body))
    {status, Jason.decode!(body)}
  end

  defp put(ctx, token, fields \\ %{}, name \\ "preview") do
    body =
      Map.merge(
        %{tenant: "t", owner_actor_uid: "uid-b", owner_zone: "reviewer", endpoint: "web"},
        fields
      )
      |> Map.reject(&match?({_, :omit}, &1))

    api(ctx, :put, "/routes/named/" <> name, token, body)
  end

  defp remove(ctx, token, name \\ "preview", tenant \\ "t"),
    do: api(ctx, :delete, "/routes/named/#{name}?tenant=#{tenant}", token)

  defp events(ctx, host, headers \\ [{"x-mesh-authorization", "Bearer a"}]) do
    ref =
      Finch.build(:get, ctx.url <> "/events", [{"host", host} | headers])
      |> Finch.async_request(__MODULE__.Client)

    assert_receive {^ref, {:status, 200}}, 2_000
    assert_receive {^ref, {:data, "data: alive" <> _}}, 2_000
    ref
  end

  defp assert_cut(ctx, ref) do
    assert_receive {^ref, {:error, _}}, 1_000
    assert StreamProxy.active_stream_count(ctx.opts[:stream_proxy]) == 0
  end

  defp owner(ctx, name \\ "preview") do
    case RouteSync.named_route(name, ctx.opts) do
      {:ok, route} -> route.owner_actor_uid
      {:error, :not_found} -> nil
    end
  end

  # The whole browser sign-in, through the shared auth host.
  defp sign_in(ctx, host) do
    get = fn url, opts -> Router.call(Plug.Test.conn(:get, url), opts) end
    assert %{status: 302} = login = get.("https://#{host}/.mesh/login", ctx.opts)
    [authorize] = Plug.Conn.get_resp_header(login, "location")
    query = URI.decode_query(URI.parse(authorize).query)
    exchange = fn "provider", _, _ -> {:ok, principal("a", "client"), query["nonce"]} end

    callback = "https://#{@auth}/.mesh/oauth/callback?state=#{query["state"]}&code=provider"
    assert %{status: 303} = handoff = get.(callback, [oidc_exchange: exchange] ++ ctx.opts)
    [location] = Plug.Conn.get_resp_header(handoff, "location")
    assert String.starts_with?(location, "https://#{host}/.mesh/callback?code=")
    assert %{status: 303} = session = get.(location, ctx.opts)
    assert get.(location, ctx.opts).status == 401
    [cookie] = Plug.Conn.get_resp_header(session, "set-cookie")
    {"cookie", hd(String.split(cookie, ";"))}
  end

  describe "word routes" do
    test "expose mints a readable host, and unexpose retires it and cuts its streams", ctx do
      assert {200, %{"route_id" => id} = exposed} = expose(ctx, "b")
      assert id =~ ~r/\Aa-[a-z]+-[a-z]+\z/
      refute is_map_key(exposed, "alias")
      host = "#{id}.#{@domain}"
      ref = events(ctx, host)

      assert {404, _, _} = tool(ctx, "c", "unexpose", %{route_id: id})
      assert {200, %{"removed" => true}} = tool(ctx, "b", "unexpose", %{route_id: id})
      assert_cut(ctx, ref)
      assert {404, _} = http(ctx, :get, "/", [{"host", host}, bearer("a")])
      assert RouteSync.route_id_taken?(id, ctx.opts)
    end

    test "the host must be exactly the one label of the route", ctx do
      {200, %{"route_id" => "a-" <> rest = id}} = expose(ctx, "b")
      assert {200, _} = http(ctx, :get, "/", [{"host", "#{id}.#{@domain}"}, bearer("a")])

      for host <- [
            "x.#{id}.#{@domain}",
            "b-#{rest}.#{@domain}",
            "#{rest}.#{@domain}",
            "#{id}.evil.localhost"
          ] do
        assert {404, _} = http(ctx, :get, "/", [{"host", host}, bearer("a")])
      end
    end

    test "browser sign-in, cookie, Origin and revocation work as on a hex route", ctx do
      {200, %{"route_id" => id}} = expose(ctx, "b")
      browser_flow(ctx, "#{id}.#{@domain}", fn -> tool(ctx, "b", "unexpose", %{route_id: id}) end)
    end
  end

  defp browser_flow(ctx, host, cut) do
    cookie = sign_in(ctx, host)
    base = [{"host", host}, cookie]
    origin = {"origin", "http://" <> host}
    html = {"accept", "text/html"}

    # The first visit shows the interstitial, and only its own origin confirms it.
    assert {200, page} = http(ctx, :get, "/", [html | base])
    assert page =~ "untrusted content"
    confirm = &http(ctx, :post, "/.mesh/interstitial/confirm", [&1 | base], "")
    assert {403, _} = confirm.({"origin", "http://sibling." <> @domain})
    assert {303, _} = confirm.(origin)
    assert {200, "{" <> _} = http(ctx, :get, "/", [html | base])

    assert {403, _} = http(ctx, :post, "/", base, "x")
    assert {403, _} = http(ctx, :post, "/", [{"origin", "http://sibling." <> @domain} | base], "x")
    assert {200, _} = http(ctx, :post, "/", [origin | base], "x")

    # The cookie belongs to one route.
    {200, %{"route_id" => other}} = expose(ctx, "c")
    assert {401, _} = http(ctx, :get, "/", [{"host", "#{other}.#{@domain}"}, cookie])

    ref = events(ctx, host, [cookie])
    cut.()
    assert_cut(ctx, ref)
    {status, _} = http(ctx, :get, "/", base)
    assert status in [403, 404]
  end

  describe "an alias claimed by a session" do
    test "serves its host for the owner that claimed it", ctx do
      assert {200, %{"route_id" => "preview", "alias" => "preview"}} = expose(ctx, "b", %{alias: "preview"})
      assert {200, _} = http(ctx, :get, "/", [{"host", "preview." <> @domain}, bearer("a")])
      assert {200, _} = http(ctx, :get, "/", [{"host", "PREVIEW." <> @domain}, bearer("a")])
      assert {401, _} = http(ctx, :get, "/", [{"host", "preview." <> @domain}])

      # A caller without a rule sees the same as for a name that does not exist.
      real = http(ctx, :get, "/", [{"host", "preview." <> @domain}, bearer("foreign")])
      assert real == http(ctx, :get, "/", [{"host", "missing." <> @domain}, bearer("foreign")])
      assert {404, _} = real
    end

    test "needs a claim zone or a tenant admin", ctx do
      assert {403, -32003, "forbidden"} = expose(ctx, "a", %{alias: "preview"})
      assert owner(ctx) == nil
      assert {200, _} = expose(ctx, "admin", %{alias: "preview"})
      assert owner(ctx) == "uid-admin"
    end

    test "refuses malformed and reserved names", ctx do
      hex = Mesh.Ingress.Hostname.mint_route_id()

      for name <- ["auth", "billing-ui", "a.b", "Preview", "-a", "a_b", hex, "a-" <> hex],
          do: assert({400, -32602, "invalid_params"} = expose(ctx, "b", %{alias: name}))

      assert {400, _, _} = expose(ctx, "b", %{alias: 7})
    end

    test "survives a reconnect of its owner and refuses each other actor", ctx do
      {200, _} = expose(ctx, "b", %{alias: "preview"})
      assert {409, -32009, "route_id_reused"} = expose(ctx, "c", %{alias: "preview"})
      assert {200, _} = expose(ctx, "b", %{alias: "preview"})

      {200, _} = tool(ctx, "b", "detach")
      caller = principal("b", "reviewer")
      binding = %{caller.runtime_binding | activation_id: "second"}
      Stub.put_token(ctx.opts[:stub], "b", %{caller | runtime_binding: binding})
      serve(ctx.opts, "b", "second", ctx.upstream)
      assert {409, _, _} = expose(ctx, "c", %{alias: "preview"})
      assert {200, _} = expose(ctx, "b", %{alias: "preview"})

      assert {:ok, %{activation_id: "second", owner_actor_uid: "uid-b"}} =
               RouteSync.lookup_route("preview", ctx.opts)
    end

    test "unexpose cuts the streams and retires the alias until an admin rebinds it", ctx do
      {200, _} = expose(ctx, "b", %{alias: "preview"})
      ref = events(ctx, "preview." <> @domain)
      assert {404, _, _} = tool(ctx, "c", "unexpose", %{route_id: "preview"})
      assert {200, _} = tool(ctx, "b", "unexpose", %{route_id: "preview"})
      assert_cut(ctx, ref)
      assert {409, _, _} = expose(ctx, "b", %{alias: "preview"})
      assert {409, %{"error" => "route_id_reused"}} = put(ctx, "admin")
      assert {200, %{"rebind_generation" => 1}} = put(ctx, "admin", %{rebind: true})
      assert {200, _} = http(ctx, :get, "/", [{"host", "preview." <> @domain}, bearer("a")])
    end

    test "browser sign-in, cookie, Origin and an admin removal", ctx do
      {200, _} = expose(ctx, "b", %{alias: "preview"})
      browser_flow(ctx, "preview." <> @domain, fn -> assert {200, _} = remove(ctx, "admin") end)
    end
  end

  describe "the admin endpoint" do
    test "binds an alias, and moves it only with rebind", ctx do
      assert {200, bound} = put(ctx, "admin")

      assert %{
               "alias" => "preview",
               "hostname" => "preview." <> @domain,
               "owner_actor_uid" => "uid-b",
               "rebind_generation" => 0
             } = bound

      ref = events(ctx, "preview." <> @domain)
      move = %{owner_actor_uid: "uid-c"}
      assert {409, %{"error" => "route_id_reused"}} = put(ctx, "admin", move)
      assert {409, _} = put(ctx, "admin", Map.put(move, :rebind, false))
      assert owner(ctx) == "uid-b"
      refute_received {^ref, {:error, _}}

      assert {200, %{"rebind_generation" => 1}} = put(ctx, "admin", Map.put(move, :rebind, true))
      assert_cut(ctx, ref)
      assert owner(ctx) == "uid-c"
      assert {200, _} = http(ctx, :get, "/", [{"host", "preview." <> @domain}, bearer("a")])

      operations =
        for %{action: :admin} = event <- Audit.recent_events(ctx.opts[:audit_server]) do
          assert %{tenant_id: "t", actor_id: "admin", route_id: "preview"} = event
          {event.operation, event.target_id}
        end

      assert operations ==
               [{"bind", "uid-b"}, {"bind", "uid-c"}, {"bind", "uid-c"}, {"rebind", "uid-c"}]
    end

    test "a rebind ends each right of the previous owner", ctx do
      {200, _} = expose(ctx, "b", %{alias: "preview"})
      cookie = sign_in(ctx, "preview." <> @domain)
      base = [{"host", "preview." <> @domain}, {"accept", "text/html"}, cookie]
      origin = {"origin", "http://preview." <> @domain}
      assert {303, _} = http(ctx, :post, "/.mesh/interstitial/confirm", [origin | base], "")
      assert {200, "{" <> _} = http(ctx, :get, "/", base)

      {:ok, session} = SessionSup.owner(principal("b", "reviewer"), ctx.opts)
      viewer = principal("a", "client")
      assert {:ok, _} = Mesh.Session.route(session, "preview", viewer, ctx.opts)

      {:ok, code} = Login.issue_handoff_code(viewer, "preview", ctx.opts)
      assert {200, _} = put(ctx, "admin", %{owner_actor_uid: "uid-c", rebind: true})

      # The viewer signed in to the application of the previous owner. Neither
      # the cookie nor an open sign-in or tab gives a right to the next one.
      stale = fn ->
        assert {302, _} = http(ctx, :get, "/", base)
        assert {401, _} = http(ctx, :get, "/", [{"host", "preview." <> @domain}, cookie])

        for path <- ["interstitial", "wake"],
            do: assert({403, _} = http(ctx, :post, "/.mesh/#{path}/confirm", [origin | base], ""))
      end

      stale.()
      callback = Plug.Test.conn(:get, "https://preview.#{@domain}/.mesh/callback?code=#{code}")
      assert %{status: 401} = refused = Router.call(callback, ctx.opts)
      assert Plug.Conn.get_resp_header(refused, "set-cookie") == []

      # A new sign-in works, and the interstitial asks again.
      fresh = [{"host", "preview." <> @domain}, {"accept", "text/html"}, sign_in(ctx, "preview." <> @domain)]
      assert {200, page} = http(ctx, :get, "/", fresh)
      assert page =~ "untrusted content"
      assert {:error, :not_found} = Mesh.Session.route(session, "preview", viewer, ctx.opts)
      assert {404, _, _} = tool(ctx, "b", "unexpose", %{route_id: "preview"})
      assert {409, _, _} = expose(ctx, "b", %{alias: "preview"})
      assert owner(ctx) == "uid-c"

      # The alias returns to the first actor. The first cookie does not.
      assert {200, %{"rebind_generation" => 2}} = put(ctx, "admin", %{rebind: true})
      stale.()
      assert {:error, :not_found} = Mesh.Session.route(session, "preview", viewer, ctx.opts)
    end

    test "an unexpose that waited behind a rebind does not touch the next owner", ctx do
      {200, _} = expose(ctx, "b", %{alias: "preview"})
      {:ok, session} = SessionSup.owner(principal("b", "reviewer"), ctx.opts)
      {:ok, route} = RouteSync.lookup_route("preview", ctx.opts)
      sync = Process.whereis(ctx.opts[:route_sync])
      :ok = :sys.suspend(sync)

      # The session still sees its own binding when it sends the retirement.
      rebind =
        Task.async(fn -> RouteSync.rebind_named_route(%{route | owner_actor_uid: "uid-c"}, ctx.opts) end)

      queued(sync, :rebind_named)
      unexpose = Task.async(fn -> Mesh.Session.unexpose(session, "preview", ctx.opts) end)
      queued(sync, :retire_binding)
      :ok = :sys.resume(sync)

      assert {:ok, %{rebind_generation: 1} = moved} = Task.await(rebind)
      assert {:error, :not_found} = Task.await(unexpose)
      assert {:ok, ^moved} = RouteSync.lookup_route("preview", ctx.opts)
    end

    defp queued(pid, call, attempts \\ 400)
    defp queued(_, call, 0), do: flunk("#{call} did not arrive")

    defp queued(pid, call, n) do
      {:messages, messages} = Process.info(pid, :messages)

      unless Enum.any?(messages, &match?({:"$gen_call", _, op} when elem(op, 0) == call, &1)) do
        Process.sleep(5)
        queued(pid, call, n - 1)
      end
    end

    test "takes the zone of the owner only from its session or the runtime", ctx do
      actor(ctx.opts, "uid-r", "restricted")
      hidden = %{owner_actor_uid: "uid-r"}

      # A viewer may reach "reviewer". The actor is not there.
      assert {403, %{"error" => "owner_zone_mismatch"}} = put(ctx, "admin", hidden)
      assert {403, _} = put(ctx, "admin", Map.put(hidden, :rebind, true))
      assert owner(ctx) == nil
      assert {200, %{"owner_zone" => "restricted"}} = put(ctx, "admin", Map.put(hidden, :owner_zone, :omit))
      assert {404, _} = http(ctx, :get, "/", [{"host", "preview." <> @domain}, bearer("a")])

      # No source knows the first actor. The answers for the others do not match.
      actor(ctx.opts, "uid-b", "reviewer", "uidy")
      actor(ctx.opts, "uid-z", "")
      Stub.put_route(ctx.opts[:stub], "t", "uidw", %{tenant_id: "other", actor_uid: "uid-w", zone: "reviewer"})

      for uid <- ~w(uid-x uid-y uid-z uid-w), zone <- ["reviewer", :omit] do
        assert {422, %{"error" => "owner_zone_unverified"}} =
                 put(ctx, "admin", %{owner_actor_uid: uid, owner_zone: zone}, "second")
      end

      assert owner(ctx, "second") == nil

      # The caller may name the route by which the runtime knows the actor.
      actor(ctx.opts, "uid-x", "reviewer", "a-brave-otter")
      by_route = %{owner_actor_uid: "uid-x", source_route_id: "a-brave-otter"}
      assert {200, %{"owner_zone" => "reviewer"}} = put(ctx, "admin", by_route, "second")
      other = %{by_route | owner_actor_uid: "uid-v"}
      assert {422, _} = put(ctx, "admin", other, "third")
      assert {400, _} = put(ctx, "admin", %{source_route_id: "../x"}, "third")

      # A live session is the newer source.
      actor(ctx.opts, "uid-c", "client")
      {200, _} = tool(ctx, "c", "attach")
      assert {200, %{"owner_zone" => "reviewer"}} = put(ctx, "admin", %{owner_actor_uid: "uid-c"}, "fourth")
    end

    test "needs an admin that the audit log can name", ctx do
      Stub.put_token(ctx.opts[:stub], "dotted", principal("ad.min", "admin"))
      assert {403, %{"error" => "unauditable_identity"}} = put(ctx, "dotted")
      {200, _} = put(ctx, "admin")
      assert {403, _} = remove(ctx, "dotted")
      assert owner(ctx) == "uid-b"
    end

    test "explain names the zone of the current owner", ctx do
      {200, _} = expose(ctx, "b", %{alias: "preview"})
      {200, _} = tool(ctx, "a", "attach")
      explain = fn -> CLI.run(~w(explain --tenant t a route:preview), [credential: "admin"] ++ ctx.opts) end
      assert {:ok, %{to_zone: "reviewer"}} = explain.()
      move = %{owner_actor_uid: "uid-admin", owner_zone: "admin", rebind: true}
      assert {200, _} = put(ctx, "admin", move)
      assert {:ok, %{to_zone: "admin"}} = explain.()

      # The session of "b" and the runtime still know the name.
      Stub.put_route(ctx.opts[:stub], "t", "preview", %{tenant_id: "t", zone: "reviewer"})
      assert {200, _} = remove(ctx, "admin")
      assert {:error, :not_found} = explain.()
      by_name = ~w(explain --tenant t a preview)
      assert {:error, :not_found} = CLI.run(by_name, [credential: "admin"] ++ ctx.opts)
    end

    test "refuses each caller that is not an admin of the tenant", ctx do
      assert {401, _} = put(ctx, nil)
      assert {401, _} = put(ctx, "unknown")
      assert {401, _} = remove(ctx, nil)

      for token <- ~w(a b foreign) do
        assert {403, %{"error" => "forbidden"}} = put(ctx, token)
        assert {403, _} = remove(ctx, token)
      end

      # An admin has no right in another tenant.
      assert {403, _} = put(ctx, "admin", %{tenant: "other"})
      assert {403, _} = remove(ctx, "admin", "preview", "other")
      assert owner(ctx) == nil
      assert not Enum.any?(Audit.recent_events(ctx.opts[:audit_server]), &(&1.action == :admin))
    end

    test "takes no upstream address and no malformed field", ctx do
      for bad <- [
            %{upstream_url: "http://169.254.169.254/"},
            %{service_url: "http://evil.example.net"},
            %{route_kind: "ephemeral"},
            %{rebind_generation: 9},
            %{endpoint: "http://evil.example.net"},
            %{endpoint: "web/../x"},
            %{endpoint: "web\n"},
            %{endpoint: nil},
            %{owner_actor_uid: ""},
            %{owner_actor_uid: "uid.with.dots"},
            %{owner_actor_uid: 7},
            %{owner_zone: ""},
            %{owner_zone: nil},
            %{activation_id: ""},
            %{rebind: "true"},
            %{rebind: nil},
            %{allow_zones: "client"},
            %{allow_groups: [""]},
            %{allow_principals: [1]},
            %{tenant: nil}
          ] do
        assert {400, _} = put(ctx, "admin", bad)
      end

      for name <- ["auth", "billing-ui", "UP", "a_b", "a.b"],
          do: assert({400, %{"error" => "invalid_alias"}} = put(ctx, "admin", %{}, name))

      assert {400, _} = http(ctx, :put, "/routes/named/preview", [bearer("admin")], "{")
      assert {400, _} = api(ctx, :delete, "/routes/named/preview", "admin")
      assert {400, _} = api(ctx, :delete, "/routes/named/preview?tenant[]=t", "admin")
      assert owner(ctx) == nil
    end

    test "narrows the audience of the alias", ctx do
      {200, _} = expose(ctx, "b", %{alias: "preview"})
      {:ok, session} = SessionSup.owner(principal("b", "reviewer"), ctx.opts)
      viewer = principal("a", "client")
      assert {:ok, _} = Mesh.Session.route(session, "preview", viewer, ctx.opts)

      assert {200, _} = put(ctx, "admin", %{allow_principals: ["someone"], activation_id: "first"})
      assert {403, _} = http(ctx, :get, "/", [{"host", "preview." <> @domain}, bearer("a")])
      assert {:error, :not_found} = Mesh.Session.route(session, "preview", viewer, ctx.opts)

      assert {200, _} = put(ctx, "admin", %{allow_zones: ["client"]})
      assert {200, _} = http(ctx, :get, "/", [{"host", "preview." <> @domain}, bearer("a")])
      assert {:ok, %{allow_zones: ["client"]}} = Mesh.Session.route(session, "preview", viewer, ctx.opts)
    end

    @tag :tmp_dir
    test "a mailbox process exit during expose still rolls back the published alias", %{tmp_dir: dir} = ctx do
      mailbox = start_supervised!({Mesh.Store.Mailbox, name: nil, backend: :disk, data_dir: dir})

      {:ok, config} =
        Mesh.Config.validate(%{
          wedges: %{
            ingress: %{
              enabled: true,
              local_dev_only: true,
              auth_host: @auth,
              sandbox_domain: @domain,
              route_id_format: :words,
              named_routes: %{enabled: true, claim_zones: ["reviewer"]}
            }
          },
          adapters: %{mailbox_store: %{backend: :disk, data_dir: dir}}
        })

      opts = Keyword.merge(ctx.opts, config: config, mailbox_store: mailbox)
      owner_p = principal("b", "reviewer")
      {:ok, session} = Mesh.Session.start_link(opts, {owner_p, nil, 0, nil, nil})

      assert {:ok, _} =
               Mesh.Session.expose(
                 session,
                 %{endpoint: "web", alias: "preview", allow_principals: ["alice"]},
                 opts
               )

      assert {:ok, %{allow_principals: ["alice"]}} = RouteSync.lookup_route("preview", opts)

      # Stop the mailbox store so Mailbox.save exits during the broadening update.
      :ok = GenServer.stop(mailbox, :normal)

      assert {:error, :unavailable} =
               Mesh.Session.expose(
                 session,
                 %{endpoint: "web", alias: "preview", allow_principals: nil},
                 opts
               )

      # Rollback ran despite the mailbox exit and restored the narrowed audience.
      assert {:ok, %{allow_principals: ["alice"], owner_actor_uid: "uid-b"}} =
               RouteSync.lookup_route("preview", opts)
    end

    test "changes nothing while the audit sink is down", ctx do
      {200, _} = put(ctx, "admin")
      ref = events(ctx, "preview." <> @domain)
      :ok = Audit.set_sink_status(:down, ctx.opts[:audit_server])
      assert {503, %{"error" => "audit_unavailable"}} = put(ctx, "admin", %{owner_actor_uid: "uid-c", rebind: true})
      assert {503, _} = put(ctx, "admin", %{}, "second")
      assert {503, _} = remove(ctx, "admin")
      assert {owner(ctx), owner(ctx, "second")} == {"uid-b", nil}

      # Live traffic keeps its stream (MESH-12).
      assert_receive {^ref, {:data, _}}, 1_000
      :ok = Audit.set_sink_status(:up, ctx.opts[:audit_server])
      assert {200, %{"removed" => true}} = remove(ctx, "admin")
      assert_cut(ctx, ref)
    end

    test "removes only an alias of the tenant", ctx do
      assert {404, _} = remove(ctx, "admin")
      {200, %{"route_id" => id}} = expose(ctx, "b")
      assert {404, _} = remove(ctx, "admin", id)
      assert {:ok, _} = RouteSync.lookup_route(id, ctx.opts)

      foreign = %{
        route_id: "theirs",
        tenant_id: "other",
        owner_actor_uid: "uid-x",
        owner_zone: "z",
        endpoint_name: "web"
      }

      {:ok, _} = RouteSync.put_named_route(foreign, ctx.opts)
      assert {404, _} = remove(ctx, "admin", "theirs")
      assert {409, _} = put(ctx, "admin", %{rebind: true}, "theirs")
      assert owner(ctx, "theirs") == "uid-x"

      {200, _} = put(ctx, "admin")
      assert {200, _} = remove(ctx, "admin")
      assert {404, _} = remove(ctx, "admin")
    end

    test "is not served on a sandbox host", ctx do
      {200, _} = expose(ctx, "b", %{alias: "preview"})
      body = Jason.encode!(%{tenant: "t", owner_actor_uid: "uid-c", owner_zone: "reviewer", endpoint: "web"})
      headers = [{"host", "preview." <> @domain}, bearer("a")]
      # The application behind the alias answers.
      assert {200, echo} = http(ctx, :put, "/routes/named/second", headers, body)
      assert %{"method" => "PUT", "body" => ^body} = Jason.decode!(echo)
      assert owner(ctx, "second") == nil
    end

    test "/mcp of the mesh does not hide the same path of an application", ctx do
      {200, _} = expose(ctx, "b", %{alias: "preview"})
      headers = [{"host", "preview." <> @domain}, bearer("a")]

      for method <- [:get, :delete] do
        assert {200, echo} = http(ctx, method, "/mcp", headers)
        assert Jason.decode!(echo)["method"] == method |> to_string() |> String.upcase()
        assert {405, _} = http(ctx, method, "/mcp", [bearer("a")])
      end
    end
  end

  describe "with the defaults" do
    @describetag ingress: %{}

    test "expose mints hex and refuses an alias, and the endpoint does not exist", ctx do
      assert {200, %{"route_id" => id} = exposed} = expose(ctx, "b")
      assert id =~ ~r/\A[a-f0-9]{32}\z/

      assert Enum.sort(Map.keys(exposed)) ==
               ~w(allow_groups allow_principals allow_zones endpoint route_id)

      assert {403, _, _} = expose(ctx, "b", %{alias: "preview"})
      assert {403, _, _} = expose(ctx, "admin", %{alias: "preview"})

      # Also without a credential, so the answer does not depend on it.
      for token <- [nil, "admin", "a"] do
        assert {404, %{"error" => "not_found"}} = put(ctx, token)
        assert {404, _} = remove(ctx, token)
      end

      for host <- ["preview", "a-brave-otter"],
          do: assert({404, _} = http(ctx, :get, "/", [{"host", "#{host}.#{@domain}"}, bearer("a")]))

      assert {404, _} = http(ctx, :get, "/.mesh/login", [{"host", "preview." <> @domain}])
    end
  end
end
