defmodule Mesh.MCPTest do
  use ExUnit.Case, async: true
  import Mesh.TestSupport
  alias Mesh.{ReplyToken, Session, SessionSup}

  setup tags do
    lease = Map.get(tags, :http_lease_ms, 30_000)
    context = mesh(__MODULE__, http: true, limits: %{http_attachment_lease_ms: lease})

    {{Bandit, _}, listener, _, _} =
      Enum.find(Supervisor.which_children(context.sup), &match?({{Bandit, _}, _, _, _}, &1))

    {:ok, {_, port}} = ThousandIsland.listener_info(listener)
    start_supervised!({Finch, name: __MODULE__.Client})
    Map.put(context, :url, "http://127.0.0.1:#{port}")
  end

  test "health, MCP initialization, and all eleven tools over TCP", %{url: url} do
    assert {:ok, %{status: 200, body: body}} =
             Finch.build(:get, url <> "/healthz") |> Finch.request(__MODULE__.Client)

    assert Jason.decode!(body) == %{"status" => "ok"}

    assert {200, %{"result" => %{"capabilities" => %{"tools" => _}}}} =
             post(url, "a", %{jsonrpc: "2.0", id: 1, method: "initialize"})

    assert {200, %{"result" => %{"tools" => tools}}} =
             post(url, "a", %{jsonrpc: "2.0", id: 2, method: "tools/list"})

    assert Enum.map(tools, & &1["name"]) ==
             ~w(attach park detach mesh_inbox ack set_topics peers notify ask reply expose unexpose)
  end

  test "/mcp answers each other method with 405, with and without a credential", %{url: url} do
    for method <- [:get, :delete, :put], headers <- [[], [{"x-mesh-authorization", "Bearer a"}]] do
      assert {:ok, response} =
               Finch.build(method, url <> "/mcp", [{"accept", "text/event-stream"} | headers])
               |> Finch.request(__MODULE__.Client)

      assert response.status == 405
      assert {"allow", "POST"} in response.headers
      assert Jason.decode!(response.body) == %{"error" => "method_not_allowed"}
    end

    assert {200, _} = post(url, "a", rpc("attach"))
  end

  @tag http_lease_ms: 600
  test "MCP activity renews a disconnected HTTP attachment before it parks and wakes", ctx do
    %{url: url, opts: opts, b: b} = ctx
    close = [{"connection", "close"}]
    assert {200, _} = post(url, "b", rpc("attach"), close)
    assert {:ok, pid} = SessionSup.owner(b, opts)
    assert {:attached, %{monitor: nil, http_deadline: first}} = :sys.get_state(pid)
    Process.sleep(50)
    assert {200, _} = post(url, "b", rpc("mesh_inbox"), close)
    assert {:attached, %{http_deadline: renewed}} = :sys.get_state(pid)
    assert renewed > first
    Process.sleep(50)
    assert {200, _} = post(url, "b", %{jsonrpc: "2.0", id: 8, method: "tools/list"}, close)
    assert {:attached, %{http_deadline: last}} = :sys.get_state(pid)
    assert last > renewed

    await_state(pid, :parked, :idle)
    assert {200, _} = tool(url, "a", "attach")
    assert {200, _} = tool(url, "a", "notify", %{target: "b", payload: "wake up"})
    await_state(pid, :parked, :sent)
    assert Mesh.Adapter.Stub.wakes(opts[:stub]) == [{"t", "uid-b", "first"}]
    assert {200, _} = tool(url, "b", "attach")
    assert {:ok, ^pid} = SessionSup.owner(b, opts)
    assert {:ok, %{state: :attached, generation: 2}} = Session.info(pid)
    assert {200, %{"messages" => [%{"payload" => "wake up"}]}} = tool(url, "b", "mesh_inbox")
  end

  defp await_state(pid, state, wake, attempts \\ 200) do
    case Session.info(pid) do
      {:ok, %{state: ^state, wake: ^wake}} -> :ok
      _ when attempts > 0 ->
        Process.sleep(10)
        await_state(pid, state, wake, attempts - 1)

      other -> flunk("unexpected HTTP session state #{inspect(other)}")
    end
  end

  test "attach validates the client counter and cannot lower the verified epoch", %{
    url: url,
    opts: opts,
    a: a
  } do
    assert {:ok, ^a, 0} = Mesh.Runtime.verify_caller_with_epoch("a", opts)
    Mesh.Adapter.Stub.put_token(opts[:stub], "a", a, session_epoch: 12)
    assert {:ok, ^a} = Mesh.Runtime.verify_caller("a", opts)
    assert {:ok, ^a, 12} = Mesh.Runtime.verify_caller_with_epoch("a", opts)

    for epoch <- [-1, 0.5, "7", nil],
        do: assert({400, _} = tool(url, "a", "attach", %{session_epoch: epoch}))

    assert {200, _} = tool(url, "a", "attach", %{session_epoch: 1})
    assert {:ok, pid} = SessionSup.owner(a, opts)
    assert {:ok, %{session_epoch: 12}} = Session.info(pid)
    assert {400, _} = tool(url, "a", "attach", %{session_epoch: 13})
    assert {:ok, %{session_epoch: 12}} = Session.info(pid)
    assert {400, _} = tool(url, "a", "detach", %{session_epoch: 13})
    assert {200, _} = tool(url, "a", "attach", %{session_epoch: 2})
  end

  test "lagging sessions return HTTP 503 and the policy error code", %{opts: opts} do
    for token <- ~w(a b), do: assert(request(opts, token, "attach") == 200)
    table = :ets.new(:new_policy, [:set])
    {:ok, snapshot} = Mesh.PolicyStore.get_snapshot(opts[:table])
    :ets.insert(table, {:snapshot, %{snapshot | version: 2}})
    caller = Keyword.put(opts, :table, table)

    for tool <- ~w(notify ask) do
      conn =
        Plug.Test.conn(:post, "/mcp", Jason.encode!(rpc(tool, %{target: "b", payload: "q"})))
        |> Plug.Conn.put_req_header("x-mesh-authorization", "Bearer a")
        |> Mesh.Router.call(caller)

      assert conn.status == 503

      assert %{"error" => %{"code" => -32053, "message" => "policy_lagging"}} =
               Jason.decode!(conn.resp_body)
    end
  end

  test "VerifyCaller is the only authority for an attachment", %{url: url} do
    assert {401, _} = post(url, nil, rpc("attach"), [{"authorization", "Bearer a"}])

    assert {401, _} =
             post(url, "a", rpc("attach"), [
               {"authorization", "Bearer eyJhbGciOiJSUzI1NiJ9.e30.sig"}
             ])

    assert {401, _} = post(url, "a", rpc("attach"), [{"x-mesh-authorization", "Bearer b"}])
    assert {401, _} = post(url, "unverified", rpc("attach"))

    for field <- ~w(tenant_id actor_id zone groups runtime_binding attested_topics) do
      assert {400, _} = tool(url, "a", "attach", %{field => "untrusted"})
    end

    assert {404, _} = tool(url, "a", "mesh_inbox")
  end

  test "attested topics survive replacements and peers obey directed tenant policy", %{
    url: url,
    opts: opts
  } do
    attach(url, ~w(a b foreign))
    repo = %{"kind" => "repo", "key" => "org/app"}
    role = %{"kind" => "role", "key" => "reviewer"}
    assert {403, _} = tool(url, "b", "set_topics", %{topics: [role]})

    assert {400, _} =
             tool(url, "b", "set_topics", %{topics: [Map.put(repo, "source", "attested")]})

    assert {200, _} = tool(url, "b", "set_topics", %{topics: [repo]})

    assert {200, %{"peers" => [%{"actor_id" => "b", "topics" => topics}]}} =
             tool(url, "a", "peers", %{topic: repo})

    assert topics == [Map.put(role, "source", "attested"), Map.put(repo, "source", "claimed")]
    assert {200, %{"peers" => []}} = tool(url, "b", "peers")
    assert {200, _} = tool(url, "b", "set_topics", %{topics: []})
    assert [] = :pg.get_local_members(opts[:pg], {:topic, "t", "repo", "org/app"})
    assert {200, %{"peers" => [%{"actor_id" => "b"}]}} = tool(url, "a", "peers", %{topic: role})
    assert {404, _} = tool(url, "a", "notify", %{target: "foreign", payload: "x"})
    assert {404, _} = tool(url, "a", "ask", %{target: "foreign", payload: "x"})
    assert {404, _} = tool(url, "b", "notify", %{target: "a", payload: "x"})
    assert {200, %{"msg_id" => id}} = tool(url, "a", "notify", %{target: "b", payload: "x"})

    assert {200, %{"messages" => [%{"from" => "anonymous-client", "msg_id" => ^id} = message]}} =
             tool(url, "b", "mesh_inbox")

    assert Map.keys(message) |> Enum.sort() ==
             ~w(from from_zone hop_count msg_id payload received_at reply_to tenant_id topic)

    assert {200, %{"messages" => [^message]}} = tool(url, "b", "mesh_inbox")
    assert {200, %{"acknowledged" => 1}} = tool(url, "b", "ack", %{msg_ids: [id]})
    assert {200, %{"messages" => []}} = tool(url, "b", "mesh_inbox")
    assert {200, _} = tool(url, "b", "detach")
    assert {404, _} = tool(url, "a", "notify", %{target: "b", payload: "x"})
  end

  test "one recipient, one answer. Exact retries succeed without duplicate delivery", %{
    url: url,
    b: b,
    opts: opts
  } do
    attach(url, ~w(a b c foreign))
    assert {200, %{"ask_id" => id}} = tool(url, "a", "ask", %{target: "b", payload: "review"})

    assert {200, %{"messages" => [%{"reply_to" => token, "from" => "anonymous-client"}]}} =
             tool(url, "b", "mesh_inbox")

    args = %{reply_token: token, payload: %{approved: true}}
    for wrong <- ~w(a c foreign), do: assert(match?({404, _}, tool(url, wrong, "reply", args)))
    {:ok, claims} = ReplyToken.verify(token, b, opts)
    {:ok, expired} = ReplyToken.mint(%{claims | expiry: System.system_time(:second) - 1}, opts)
    {:ok, unknown} = ReplyToken.mint(%{claims | ask_id: "unknown"}, opts)

    for invalid <- [expired, unknown, "broken"],
        do: assert(match?({404, _}, tool(url, "b", "reply", %{args | reply_token: invalid})))

    assert {200, %{"status" => "accepted"}} = tool(url, "b", "reply", args)
    assert {200, %{"status" => "replayed"}} = tool(url, "b", "reply", args)
    assert {404, _} = tool(url, "b", "reply", %{args | payload: "changed"})

    assert {200, %{"messages" => [%{"msg_id" => ^id, "payload" => %{"approved" => true}}]}} =
             tool(url, "a", "mesh_inbox")

    assert {200, _} = tool(url, "a", "ack", %{msg_ids: [id]})
    assert {200, _} = tool(url, "b", "reply", args)
    assert {200, %{"messages" => []}} = tool(url, "a", "mesh_inbox")
  end

  test "an audience narrows the route policy and only the owner can remove it", context do
    %{url: url, a: a, c: c, opts: opts, foreign: foreign} = context
    start_supervised!({Mesh.RouteSync, Keyword.put(opts, :name, opts[:route_sync])})
    attach(url, ~w(a b c))
    {:ok, pid} = SessionSup.lookup({:actor, "t", "b"}, opts)
    args = %{endpoint: "web", allow_groups: ["team"], allow_principals: ["c", "foreign"]}
    assert {200, %{"route_id" => id}} = tool(url, "b", "expose", args)
    assert {:error, :not_found} = Session.route(pid, id, a)
    assert {:ok, _} = Session.route(pid, id, %{a | groups: ["team"]})
    for caller <- [c, foreign], do: assert(Session.route(pid, id, caller) == {:error, :not_found})
    assert {404, _} = tool(url, "a", "unexpose", %{route_id: id})
    assert {200, _} = tool(url, "b", "unexpose", %{route_id: id})
    assert {:error, :not_found} = Session.route(pid, id, %{a | groups: ["team"]})
  end

  defp attach(url, tokens) do
    for token <- tokens, do: assert({200, %{"state" => "attached"}} == tool(url, token, "attach"))
  end

  defp tool(url, token, name, args \\ %{}) do
    case post(url, token, rpc(name, args)) do
      {200, %{"id" => 7, "result" => %{"structuredContent" => content}}} -> {200, content}
      error -> error
    end
  end

  defp post(url, token, body, extra \\ []) do
    headers = [{"content-type", "application/json"} | extra]

    headers =
      if token, do: [{"x-mesh-authorization", "Bearer " <> token} | headers], else: headers

    request = Finch.build(:post, url <> "/mcp", headers, Jason.encode!(body))
    {:ok, response} = Finch.request(request, __MODULE__.Client)
    {response.status, Jason.decode!(response.body)}
  end
end

defmodule Mesh.RuntimeBridgeTest do
  use ExUnit.Case, async: true
  alias Mesh.{Adapter.GRPC, Principal, V1}

  # Exercise the generated stub and Mint over HTTP/2 with a unary gRPC frame.
  defmodule RuntimePlug do
    import Plug.Conn
    def init(parent), do: parent

    def call(conn, parent) do
      {:ok, <<0, size::32, payload::binary-size(size)>>, conn} = read_body(conn)
      send(parent, {conn.request_path, get_req_header(conn, "grpc-timeout"), payload})
      {status, response} = response(conn.request_path, payload)
      encoded = if response, do: response.__struct__.encode(response), else: ""
      body = if response, do: <<0, byte_size(encoded)::32, encoded::binary>>, else: ""

      conn
      |> put_resp_header("grpc-status", status)
      |> put_resp_content_type("application/grpc", nil)
      |> send_resp(200, body)
    end

    defp response("/mesh.v1.RuntimeService/VerifyCaller", payload) do
      case V1.VerifyCallerRequest.decode(payload) do
        %{credential: token} when token in ["valid", "absent", "zero"] ->
          caller = %V1.Principal{
            actor_id: "a",
            tenant_id: "t",
            zone: "client",
            expires_at: %Google.Protobuf.Timestamp{seconds: System.system_time(:second) + 120},
            attested_topics: [%V1.Topic{kind: "role", key: "author", source: :ATTESTED}]
          }

          epoch = %{"valid" => 42, "zero" => 0}[token]
          {"0", %V1.VerifyCallerResponse{principal: caller, session_epoch: epoch}}

        _ ->
          {"16", nil}
      end
    end

    defp response("/mesh.v1.RuntimeService/ResolveEndpoint", _) do
      {"0",
       %V1.ResolveEndpointResponse{
         runtime_binding: %V1.RuntimeBinding{actor_uid: "uid", activation_id: "run", runtime_ref: "pod"}
       }}
    end

    defp response("/mesh.v1.RuntimeService/LookupRoute", _),
      do: {"0", %V1.LookupRouteResponse{tenant_id: "t", actor_uid: "uid"}}

    defp response("/mesh.v1.RuntimeService/Wake", payload) do
      request = V1.WakeRequest.decode(payload)
      binding =
        case request.actor_uid do
          "missing" -> nil
          "empty" -> %V1.RuntimeBinding{actor_uid: "empty"}
          "blank-ref" -> %V1.RuntimeBinding{actor_uid: "blank-ref", activation_id: "run"}
          "uid" when request.activation_id == "stale" ->
            %V1.RuntimeBinding{actor_uid: "uid", activation_id: "unrelated", runtime_ref: "pod"}

          _ -> %V1.RuntimeBinding{actor_uid: "uid", activation_id: "run", runtime_ref: "pod"}
        end

      {"0", %V1.WakeResponse{runtime_binding: binding}}
    end
  end

  test "both adapters refuse remote plaintext before dispatching bearer metadata" do
    for endpoint <- ["runtime.mesh:443", "127.0.0.1.example:80", "localhost@remote:80", "[::2]:80"] do
      opts = [endpoint: endpoint, auth_token: "service", tls_ca_file: nil]
      assert {:error, :tls_required} = GRPC.verify_caller("caller", opts)
      assert {:error, :tls_required} =
               Mesh.Adapter.ProvisionerGRPC.ensure_actor("t", "uid", "zone", opts)

      channel = %{host: endpoint, cred: nil}
      supplied = [channel: channel, endpoint: "localhost:80", tls_ca_file: "ca.pem"] ++ opts
      assert {:error, :tls_required} = GRPC.wake("t", "uid", "run", supplied)
      assert {:error, :tls_required} =
               Mesh.Adapter.ProvisionerGRPC.suspend("t", "uid", "run", supplied)
    end

    auth = [metadata: %{"authorization" => "Bearer service"}]
    for endpoint <- ~w(localhost:80 127.0.0.1:80 [::1]:80 ::1) do
      assert :ok = GRPC.bearer_transport([endpoint: endpoint], auth, nil)
    end

    assert :ok = GRPC.bearer_transport([endpoint: "remote", allow_insecure_local: true], auth, nil)
    assert :ok = GRPC.bearer_transport([endpoint: "remote"], auth, "ca.pem")
    assert :ok = GRPC.bearer_transport([endpoint: "remote"], [], nil)
  end

  test "the out-of-process adapter sends deadlines, validates selectors and translates status" do
    listener =
      start_supervised!(
        {Bandit, plug: {RuntimePlug, self()}, ip: {127, 0, 0, 1}, port: 0, startup_log: false}
      )

    {:ok, {_, port}} = ThousandIsland.listener_info(listener)
    opts = [endpoint: "127.0.0.1:#{port}", timeout: 2_000, auth_token: "loopback"]

    assert {:ok,
            %Principal{tenant_id: "t", actor_id: "a", attested_topics: [%{source: :attested}]}} =
             GRPC.verify_caller("valid", opts)

    assert_receive {"/mesh.v1.RuntimeService/VerifyCaller", [_deadline], _}
    assert {:ok, %Principal{actor_id: "a"}, 42} = GRPC.verify_caller_with_epoch("valid", opts)
    assert {:ok, _, nil} = GRPC.verify_caller_with_epoch("absent", opts)
    assert {:ok, _, 0} = GRPC.verify_caller_with_epoch("zero", opts)
    assert {:error, :unauthorized} = GRPC.verify_caller("invalid", opts)
    assert {:ok, %{actor_uid: "uid"}} = GRPC.lookup_route("t", "web", opts)
    assert {:error, :not_found} = GRPC.lookup_route("other", "web", opts)
    assert {:ok, _} = GRPC.resolve_endpoint("t", "uid", opts)

    assert {:error, :not_found} =
             GRPC.resolve_endpoint("t", "uid", [activation_id: "stale"] ++ opts)

    assert {:ok, _} = GRPC.wake("t", "uid", "run", opts)
    assert_receive {"/mesh.v1.RuntimeService/Wake", [_], payload}

    assert %{tenant_id: "t", actor_uid: "uid", activation_id: "run"} =
             V1.WakeRequest.decode(payload)

    assert {:ok, _} = GRPC.wake("t", "uid", "previous", opts)
    assert {:error, :invalid_wake_response} = GRPC.wake("t", "uid", "stale", opts)
    assert {:error, :invalid_wake_response} = GRPC.wake("t", "uid", "", opts)

    for uid <- ~w(missing empty mismatch blank-ref) do
      assert {:error, :invalid_wake_response} = GRPC.wake("t", uid, "run", opts)
    end
  end
end
