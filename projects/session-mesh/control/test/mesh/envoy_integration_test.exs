defmodule Mesh.EnvoyIntegrationTest do
  use ExUnit.Case
  import Mesh.EnvoyFixture
  alias Mesh.{Adapter.Stub, RouteSync, StreamProxy}
  alias Mesh.Ingress.{Headers, Hostname, Login}

  if !Mesh.EnvoyFixture.binary(), do: @moduletag(skip: "requires Envoy 1.40.2")
  @moduletag :tmp_dir

  test "ext_authz enforces the browser and credential boundary through Envoy", %{tmp_dir: dir} do
    ctx = setup_mesh(__MODULE__, dir)

    caller = [
      {"cookie", "app=ok; __Host-mesh-session=drop"},
      {"authorization", "Basic app"},
      {"x-mesh-forged", "attacker"},
      {"x-mesh-user", "forged"},
      {"x-runtime-owner", "forged"} | auth()
    ]

    assert %{status: 200, headers: response, body: body} = request(ctx, caller)
    assert %{"headers" => headers} = Jason.decode!(body)
    assert headers["cookie"] == "app=ok"
    assert headers["authorization"] == "Basic app"
    assert headers["x-mesh-user"] == Headers.pseudonymous_user(ctx.route.route_id, "t", "a")
    assert headers["x-mesh-groups"] == "readers"
    refute headers["x-mesh-authorization"]
    refute headers["x-mesh-forged"]
    refute headers["x-runtime-owner"]
    assert Headers.values(response, "set-cookie") == ["app=saved; Path=/"]
    assert {"x-robots-tag", "noindex"} in response

    {:ok, sibling} = Hostname.format_host("test", Hostname.mint_route_id(), "mesh.localhost")
    # The meter endpoints stay off the public listener, with or without a caller.
    for action <- ["charge-token", "admit", "settle"],
        path <- ["/.mesh/meter/#{action}", "/.mesh//meter/#{action}"],
        headers <- [[], auth()],
        do: assert(%{status: 404, body: ""} = request(ctx, headers, path))

    assert %{status: 302, headers: apex, body: ""} = request(ctx, [], "/", "mesh.localhost")
    assert Headers.values(apex, "location") == ["https://auth.example.net/.mesh/launch"]
    assert Headers.values(apex, "cache-control") == ["no-store"]
    assert Headers.values(apex, "set-cookie") == []
    assert request(ctx, [], "/other", "mesh.localhost").status == 401

    assert %{status: 401, body: denial} = request(ctx, [])
    assert %{status: 401, body: ^denial} = request(ctx, [], "/", sibling)

    nav = [{"accept", "text/html"}, {"sec-fetch-mode", "navigate"}]
    assert %{status: 302, headers: nav_headers, body: ""} = request(ctx, nav)
    assert Headers.values(nav_headers, "location") == ["/.mesh/login"]
    assert Headers.values(nav_headers, "cache-control") == ["no-store"]
    assert Headers.values(nav_headers, "referrer-policy") == ["no-referrer"]
    assert {"x-robots-tag", "noindex"} in nav_headers
    assert %{status: 302, headers: sibling_nav, body: ""} = request(ctx, nav, "/", sibling)
    assert Headers.values(sibling_nav, "location") == ["/.mesh/login"]

    assert %{status: 401, body: ^denial} =
             request(ctx, [{"accept", "text/html"}, {"sec-fetch-mode", "cors"}])
    {:ok, code} = Login.issue_handoff_code(ctx.principal, ctx.route.route_id, ctx.opts)
    {:ok, session} = Login.exchange_handoff_code(code, ctx.route.route_id, ctx.opts)
    cookie = {"cookie", session.cookie_name <> "=" <> session.cookie_value}

    ws = [
      cookie,
      {"connection", "upgrade"},
      {"upgrade", "websocket"},
      {"sec-websocket-version", "13"},
      {"sec-websocket-key", "dGhlIHNhbXBsZSBub25jZQ=="},
      {"origin", "https://" <> sibling}
    ]

    assert request(ctx, ws).status == 403
    echo_and_revoke(ctx, cookie)
    {:ok, _} = RouteSync.put_route(%{ctx.route | parked: true, route_epoch: 2}, ctx.opts)

    assert %{status: 200, body: prompt} =
             request(ctx, [cookie, {"sec-fetch-site", "same-site"}])

    assert prompt =~ "Click to wake"
    assert Stub.wakes(ctx.opts[:stub]) == []
  end

  test "ext_authz cuts established SSE on expiry and revocation, and fails closed without authz",
       %{tmp_dir: dir} do
    ctx = setup_mesh(__MODULE__, dir)
    ref = events(ctx)
    start = System.monotonic_time(:millisecond)
    :ok = StreamProxy.expire_lease(ctx.opts[:stream_proxy])
    assert_receive {^ref, {:error, _}}, 4_900
    assert System.monotonic_time(:millisecond) - start < 5_000
    assert request(ctx).status == 503
    :ok = StreamProxy.renew_lease(ctx.opts[:stream_proxy])
    ref = events(ctx)
    start = System.monotonic_time(:millisecond)
    {:ok, _} = RouteSync.revoke_route("t", ctx.route.route_id, ctx.opts)
    assert_receive {^ref, {:error, _}}, 4_900
    assert System.monotonic_time(:millisecond) - start < 5_000
    assert request(ctx).status == 404

    route = Map.drop(ctx.route, [:hostname]) |> Map.put(:route_id, Hostname.mint_route_id())
    {:ok, live} = RouteSync.put_route(route, ctx.opts)
    assert request(ctx, auth(), "/", live.hostname).status == 200
    :ok = Supervisor.terminate_child(ctx.sup, ctx.control_id)
    assert request(ctx, auth(), "/", live.hostname).status in [403, 503]
  end

  defp echo_and_revoke(ctx, {_, cookie}) do
    {:ok, socket} =
      :gen_tcp.connect({127, 0, 0, 1}, URI.parse(ctx.url).port, [
        :binary,
        active: false,
        packet: :line
      ])

    host = ctx.route.hostname

    :ok =
      :gen_tcp.send(socket, [
        "GET /ws HTTP/1.1\r\nHost: #{host}\r\nOrigin: https://#{host}\r\nCookie: #{cookie}\r\n",
        "Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\n",
        "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n"
      ])

    assert {:ok, "HTTP/1.1 101" <> _} = :gen_tcp.recv(socket, 0, 2_000)
    read_headers(socket)
    :ok = :inet.setopts(socket, packet: :raw)
    # A masked text frame carrying "ok".
    :ok = :gen_tcp.send(socket, <<129, 130, 1, 2, 3, 4, 110, 105>>)
    assert {:ok, <<129, 2, "ok">>} = :gen_tcp.recv(socket, 4, 2_000)
    :ok = StreamProxy.expire_lease(ctx.opts[:stream_proxy])
    assert {:error, :closed} = :gen_tcp.recv(socket, 0, 2_000)
    :ok = StreamProxy.renew_lease(ctx.opts[:stream_proxy])
  end

  defp read_headers(socket) do
    case :gen_tcp.recv(socket, 0, 2_000) do
      {:ok, "\r\n"} -> :ok
      {:ok, _} -> read_headers(socket)
    end
  end
end
