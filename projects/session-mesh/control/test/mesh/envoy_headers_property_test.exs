defmodule Mesh.EnvoyHeadersPropertyTest do
  @moduledoc """
  MESH-5 and MESH-6 on the wire: random requests and responses go through

      raw client -> Envoy -> ext_authz -> Envoy -> Mesh.StreamProxy -> upstream

  so the parser of Envoy and both rewrites must agree. MESH_INGRESS_FUZZ_SEEDS
  sets the number of seeds, and MESH_INGRESS_FUZZ_SEED the first one.
  """
  use ExUnit.Case
  import Mesh.EnvoyFixture, only: [setup_mesh: 3, auth: 0]
  alias Mesh.Fuzz
  alias Mesh.Ingress.{Headers, Login}
  alias Mesh.IngressCorpus, as: Corpus

  if !Mesh.EnvoyFixture.binary(), do: @moduletag(skip: "requires Envoy 1.40.2")
  @moduletag :tmp_dir
  @moduletag timeout: 180_000

  @env "MESH_INGRESS_FUZZ"
  @seeds 200

  defmodule Upstream do
    @moduledoc "Tells the test which headers arrive, and answers with the headers of the test."
    @behaviour Plug
    @impl true
    def init(opts), do: opts

    @impl true
    def call(conn, {test, responses}) do
      send(test, {:upstream, conn.req_headers})

      if conn.request_path == "/ws" do
        Plug.Conn.upgrade_adapter(conn, :websocket, {Mesh.DevIngress.Sandbox.Echo, nil, []})
      else
        headers = Agent.get(responses, & &1)
        Plug.Conn.send_resp(%{conn | resp_headers: headers}, 200, "ok")
      end
    end
  end

  setup %{tmp_dir: dir} do
    responses = start_supervised!({Agent, fn -> [] end})
    ctx = setup_mesh(__MODULE__, dir, {Upstream, {self(), responses}})
    {:ok, code} = Login.issue_handoff_code(ctx.principal, ctx.route.route_id, ctx.opts)
    {:ok, session} = Login.exchange_handoff_code(code, ctx.route.route_id, ctx.opts)

    identity = %{
      "x-mesh-user" => Headers.pseudonymous_user(ctx.route.route_id, "t", "a"),
      "x-mesh-groups" => "readers",
      "x-mesh-route-id" => ctx.route.route_id,
      "x-mesh-target-actor-uid" => "uid-app",
      "x-mesh-target-activation-id" => "first"
    }

    Map.merge(ctx, %{responses: responses, session: session, identity: identity})
  end

  test "random requests reach the upstream clean, or do not reach it", ctx do
    generate = fn -> {Enum.random([:http1, :http2]), Corpus.request("mesh")} end

    Fuzz.run(@env, @seeds, [:http1, :http2, :denied], generate, fn protocol, items ->
      check_request(ctx, protocol, items)
    end)
  end

  test "random responses reach the browser without reserved or Domain cookies", ctx do
    generate = fn -> {Enum.random([:http1, :http2]), Corpus.response()} end

    Fuzz.run(@env, @seeds, [:http1, :http2], generate, fn protocol, items ->
      sent = for {_, name, value} <- items, do: {name, value}
      :ok = Agent.update(ctx.responses, fn _ -> sent end)
      assert %{status: 200, headers: headers} = send_request(ctx, protocol, auth())
      robots = Headers.values(headers, "x-robots-tag")
      assert robots != [] and Enum.all?(robots, &(&1 == "noindex"))

      for name <- ["set-cookie", "x-app", "x-robots"] do
        kept = for value <- Headers.values(Corpus.kept(items), name), do: String.trim(value)
        assert Enum.map(Headers.values(headers, name), &String.trim/1) == kept
      end

      [protocol]
    end)
  end

  test "edge cases of the wire format", ctx do
    token = "a." <> Base.url_encode64(~s({"iss":"mesh"}), padding: false) <> ".c"
    app = {:app, " app=ok"}
    mesh = {:mesh, "__Host-mesh-session", "evil", "__Host-mesh-session=evil"}
    upper = {:mesh, "__HOST-MESH-SESSION", "evil", "\t__HOST-MESH-SESSION =evil"}
    basic = {:other, "Basic app"}
    jwt = {:jwt, "mesh", "bEaReR \t" <> token <> " "}

    for protocol <- [:http1, :http2],
        {decision, items} <- [
          {:allow, [{:cookie, "Cookie", [mesh]}, {:cookie, "cookie", [app, {:app, "b=2"}]}]},
          {:allow, [{:cookie, "cookie", [app, {:app, "b=2"}]}, {:cookie, "COOKIE", [mesh]}]},
          {:allow, [{:cookie, "cookie", [app]}, {:cookie, "cookie", [upper, app]}, {:cookie, "cookie", [app]}]},
          {:allow, [{:cookie, "cookie", [{:blank, ""}, mesh, {:blank, " "}, app, {:blank, ""}]}]},
          {:allow, [{:cookie, "cookie", [mesh]}]},
          {if(protocol == :http1, do: :deny, else: :allow),
           [
             {:cookie, "cookie", [mesh, {:mesh, "__Host-mesh-oauth-tx", "", " __Host-mesh-oauth-tx"}]},
             {:cookie, "cookie", [app]}
           ]},
          # HPACK gives these empty values no text at all.
          {:allow, for(name <- ["accept-language", "accept-charset", "from"], do: {:app, name, ""})},
          {:allow, [{:cookie, "cookie", []}, {:auth, "authorization", [{:other, ""}]}]},
          {:deny, [{:cookie, "cookie", [mesh]}, {:cookie, "cookie", [mesh]}]},
          {:deny, [{:cookie, "cookie", [app]}, {:cookie, "cookie", [mesh]}, {:cookie, "cookie", [upper]}]},
          {:deny, [{:cookie, "cookie", [mesh, app, upper]}]},
          {:allow, [{:auth, "Authorization", [basic]}, {:auth, "authorization", [basic]}]},
          {:deny, [{:auth, "Authorization", [basic]}, {:auth, "AUTHORIZATION", [jwt]}]},
          {:deny, [{:auth, "Authorization", [jwt]}, {:auth, "authorization", [basic]}]},
          {:deny, [{:auth, "authorization", [basic, jwt]}]},
          {:allow, for(name <- ["x-mesh-charge-handle", "X-Mesh-Route-Id", "x-mesh-charge-handle"], do: {:reserved, name, "evil"})},
          {:allow, [{:reserved, "traceparent", "evil"}, {:reserved, "Traceparent", "evil"}, {:reserved, "tracestate", "evil"}]},
          {:deny, [{:reserved, "X-Mesh-Authorization", "Bearer a"}]}
        ] do
      seen = check_request(ctx, protocol, items)
      assert if(decision == :allow, do: protocol, else: :denied) in seen
    end
  end

  test "a browser session works from each Cookie field and never reaches the upstream", ctx do
    cookie = "#{ctx.session.cookie_name}=#{ctx.session.cookie_value}"

    for protocol <- [:http1, :http2],
        cookies <- [
          [cookie],
          ["app=ok; " <> cookie],
          ["app=ok", cookie],
          [cookie, "app=ok"],
          ["a=1", cookie, "b=2"]
        ] do
      flush()
      response = send_request(ctx, protocol, for(value <- cookies, do: {"cookie", value}))

      # HTTP/2 permits a field for each cookie. HTTP/1.1 permits one field, and
      # ext_authz cannot find a session that Envoy joined to another field.
      if protocol == :http2 or length(cookies) == 1 do
        assert response.status == 200
        assert_received {:upstream, seen}
        sent = Enum.flat_map(cookies, &String.split(&1, "; ")) -- [cookie]
        seen = Headers.values(seen, "cookie") |> Enum.flat_map(&String.split(&1, ";"))
        assert Enum.map(seen, &String.trim/1) == sent
      else
        assert response.status == 401
        refute_received {:upstream, _}
      end
    end
  end

  test "a second mesh cookie in another field denies a valid session", ctx do
    cookie = "#{ctx.session.cookie_name}=#{ctx.session.cookie_value}; app=ok"

    for {protocol, status} <- [http1: 403, http2: 401],
        other <- ["__Host-mesh-session=other", "__HOST-MESH-other=1"] do
      flush()
      assert send_request(ctx, protocol, [{"cookie", cookie}]).status == 200
      assert_received {:upstream, _}
      assert send_request(ctx, protocol, [{"cookie", cookie}, {"cookie", other}]).status == status
      refute_received {:upstream, _}
    end
  end

  test "a Connection field cannot remove the verified identity from an upgrade", ctx do
    names = Map.keys(ctx.identity) ++ ["x-mesh-charge-handle", "traceparent"]

    headers = [
      {"Connection", Enum.join(["Upgrade" | names], ", ")},
      {"Upgrade", "websocket"},
      {"Sec-WebSocket-Version", "13"},
      {"Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ=="}
    ]

    {:ok, socket} = connect(ctx)
    :ok = :gen_tcp.send(socket, http1_request(ctx, "/ws", auth() ++ headers))
    assert {:ok, "HTTP/1.1 101" <> _} = :gen_tcp.recv(socket, 0, 5_000)
    assert_received {:upstream, seen}
    Corpus.assert_upstream([], seen, ctx.identity)
    :gen_tcp.close(socket)
  end

  defp check_request(ctx, protocol, items) do
    flush()
    response = send_request(ctx, protocol, auth() ++ Corpus.headers(items))

    denied? = Corpus.mesh_token?(items, "mesh") or Corpus.ambiguous?(items)

    if denied? or (response.status == 401 and protocol == :http1 and joined_name?(items)) do
      # The stream proxy finds what the comma join of Envoy hides from ext_authz.
      assert response.status in [401, 403]
      refute_received {:upstream, _}
      [:denied]
    else
      assert response.status == 200
      assert_received {:upstream, seen}
      Corpus.assert_upstream(items, seen, ctx.identity)
      [protocol]
    end
  end

  # The comma join gives a cookie without "=" another name if a second field
  # follows. A sign-in cookie then counts as a session, which can only deny.
  defp joined_name?(items) do
    fields = for {:cookie, _, parts} <- items, do: parts

    names = for {:mesh, _, _, text} <- List.flatten(fields), not String.contains?(text, "="), do: text
    length(fields) > 1 and names != []
  end

  defp flush do
    receive do
      {:upstream, _} -> flush()
    after
      0 -> :ok
    end
  end

  ## Clients that change no header

  defp connect(ctx) do
    :gen_tcp.connect({127, 0, 0, 1}, URI.parse(ctx.url).port, [:binary, active: false])
  end

  defp http1_request(ctx, path, headers) do
    fields = for {name, value} <- headers, do: [name, ": ", value, "\r\n"]
    ["GET ", path, " HTTP/1.1\r\nHost: ", ctx.route.hostname, "\r\n", fields, "\r\n"]
  end

  defp send_request(ctx, :http1, headers) do
    {:ok, socket} = connect(ctx)
    :ok = :gen_tcp.send(socket, http1_request(ctx, "/", headers ++ [{"Connection", "close"}]))
    [head | _] = socket |> read("") |> String.split("\r\n\r\n", parts: 2)
    ["HTTP/1.1 " <> <<status::binary-size(3), _::binary>> | lines] = String.split(head, "\r\n")

    headers =
      for line <- lines, [name, value] = String.split(line, ":", parts: 2) do
        {String.downcase(name), String.trim(value)}
      end

    %{status: String.to_integer(status), headers: headers}
  end

  # HTTP/2 permits no upper case in a name and no space around a value.
  defp send_request(ctx, :http2, headers) do
    headers = for {name, value} <- headers, do: {String.downcase(name), String.trim(value)}
    options = [mode: :passive, hostname: ctx.route.hostname]
    {:ok, http} = Mint.HTTP2.connect(:http, "127.0.0.1", URI.parse(ctx.url).port, options)
    {:ok, http, ref} = Mint.HTTP2.request(http, "GET", "/", headers, nil)
    events = events(http, ref, [])
    {:status, _, status} = List.keyfind(events, :status, 0)
    {:headers, _, headers} = List.keyfind(events, :headers, 0)
    %{status: status, headers: headers}
  end

  defp events(http, ref, events) do
    {:ok, http, more} = Mint.HTTP2.recv(http, 0, 5_000)
    events = events ++ more

    if List.keymember?(events, :done, 0) do
      Mint.HTTP2.close(http)
      events
    else
      events(http, ref, events)
    end
  end

  defp read(socket, data) do
    case :gen_tcp.recv(socket, 0, 5_000) do
      {:ok, more} -> read(socket, data <> more)
      {:error, :closed} -> data
    end
  end
end
