defmodule Mesh.RuntimeConformanceTest do
  use ExUnit.Case, async: true
  alias Mesh.Adapter.{GRPC, ProvisionerGRPC}
  alias Mesh.{Config, Principal, TestSupport, Topic}

  @moduletag :tmp_dir

  setup %{bin: bin, tmp_dir: dir} do
    path = Path.join(dir, "fixture.json")
    File.write!(path, Jason.encode!(fixture()))
    on_exit(fn -> File.rm!(path) end)

    port =
      Port.open({:spawn_executable, bin}, [
        :binary,
        :exit_status,
        {:line, 1024},
        args: ["--listen", "127.0.0.1:0", "--fixture", path]
      ])

    {:os_pid, pid} = Port.info(port, :os_pid)

    on_exit(fn ->
      # Closing the BEAM port alone need not stop a server that ignores stdin.
      System.cmd("kill", ["-TERM", to_string(pid)], stderr_to_stdout: true)
      if Port.info(port), do: Port.close(port)
    end)

    receive do
      {^port, {:data, {:eol, "READY " <> addr}}} -> %{opts: [endpoint: addr]}
      {^port, {:exit_status, code}} -> flunk("#{bin} exited before READY with status #{code}")
    after
      5_000 -> flunk("#{bin} did not announce its listener")
    end
  end

  for {name, env} <- [
        {"substrate", "SUBSTRATE_ADAPTER_BIN"},
        {"kubernetes", "KUBERNETES_ADAPTER_BIN"}
      ] do
    describe "#{name} adapter" do
      bin = System.get_env(env) || System.find_executable("#{name}-adapter")
      @describetag bin: bin
      if !bin, do: @describetag(skip: "requires #{env}")

      test "MESH-2 verifies identity, attestation, binding and epoch", %{opts: opts} do
        assert {:ok,
                %Principal{
                  tenant_id: "t1",
                  actor_id: "coder",
                  zone: "client",
                  groups: ["team"],
                  attested_topics: [%Topic{kind: "role", key: "coder", source: :attested}],
                  runtime_binding: %{
                    actor_uid: "uid-coder",
                    activation_id: "run-coder",
                    runtime_ref: "runtime-coder"
                  }
                } = principal, 42} = GRPC.verify_caller_with_epoch("coder", opts)

        refute Principal.expired?(principal)
        assert {:ok, ^principal} = GRPC.verify_caller("coder", opts)
        assert {:ok, %Principal{tenant_id: "t2"}} = GRPC.verify_caller("foreign", opts)

        for credential <- ~w(unknown expired) do
          assert {:error, :unauthorized} = GRPC.verify_caller(credential, opts)
        end
      end

      test "MESH-1 fences endpoints by tenant and activation and routes by tenant", %{opts: opts} do
        current = Keyword.put(opts, :activation_id, "run-coder")

        assert {:ok,
                %{
                  runtime_binding: %{actor_uid: "uid-coder", activation_id: "run-coder"},
                  upstream_uri: "http://127.0.0.1:8080"
                }} = GRPC.resolve_endpoint("t1", "uid-coder", current)

        assert {:error, :not_found} = GRPC.resolve_endpoint("t2", "uid-coder", current)

        assert {:error, :not_found} =
                 GRPC.resolve_endpoint(
                   "t1",
                   "uid-coder",
                   Keyword.put(opts, :activation_id, "stale")
                 )

        assert {:ok,
                %{
                  tenant_id: "t1",
                  actor_uid: "uid-coder",
                  zone: "client",
                  endpoint: "http://127.0.0.1:8080"
                }} =
                 GRPC.lookup_route("t1", "web", opts)

        assert {:error, :not_found} = GRPC.lookup_route("t2", "web", opts)
        assert {:error, :not_found} = GRPC.lookup_route("t1", "missing", opts)
      end

      test "concurrent wakes preserve one binding within its tenant", %{opts: opts} do
        current = Keyword.put(opts, :activation_id, "run-reviewer")
        assert {:error, :not_found} = GRPC.wake("t2", "uid-reviewer", "run-reviewer", opts)

        assert {:ok, %{parked: true}} =
                 GRPC.resolve_endpoint("t1", "uid-reviewer", current)

        tasks =
          for _ <- 1..12 do
            Task.async(fn -> GRPC.wake("t1", "uid-reviewer", "run-reviewer", opts) end)
          end

        assert [
                 {:ok,
                  %{runtime_binding: %{actor_uid: "uid-reviewer", activation_id: id} = binding}}
               ] =
                 tasks |> Task.await_many(10_000) |> Enum.uniq()

        assert {:ok, %{parked: false, runtime_binding: ^binding}} =
                 GRPC.resolve_endpoint(
                   "t1",
                   "uid-reviewer",
                   Keyword.put(opts, :activation_id, id)
                 )
      end

      test "restore preserves route ownership and fences the old activation", %{opts: opts} do
        assert {:ok, _} = ProvisionerGRPC.suspend("t1", "uid-coder", "run-coder", opts)
        assert {:ok, %{actor_uid: "uid-coder"}} = GRPC.lookup_route("t1", "web", opts)

        assert {:ok, %{actor_uid: "uid-coder", activation_id: activation} = binding} =
                 ProvisionerGRPC.ensure_actor("t1", "uid-coder", "client", opts)

        refute activation in [nil, "", "run-coder"]
        assert {:ok, %Principal{runtime_binding: ^binding}} = GRPC.verify_caller("coder", opts)

        assert {:ok, %{runtime_binding: %{actor_uid: "uid-coder", activation_id: ^activation}}} =
                 GRPC.resolve_endpoint(
                   "t1",
                   "uid-coder",
                   Keyword.put(opts, :activation_id, activation)
                 )

        assert {:error, :not_found} =
                 GRPC.resolve_endpoint(
                   "t1",
                   "uid-coder",
                   Keyword.put(opts, :activation_id, "run-coder")
                 )
      end

      test "live MCP discovers a peer and delivers and acknowledges its reply", %{opts: opts} do
        url = start_control(opts[:endpoint])

        for token <- ~w(coder reviewer foreign) do
          assert %{"state" => "attached"} = tool(url, token, "attach")
        end

        assert %{
                 "peers" => [%{"actor_id" => "reviewer", "topics" => [%{"source" => "attested"}]}]
               } =
                 tool(url, "coder", "peers", %{topic: %{kind: "service", key: "reviewer"}})

        assert %{"ask_id" => id} =
                 tool(url, "coder", "ask", %{target: "reviewer", payload: "review"})

        assert %{"messages" => [%{"reply_to" => token, "payload" => "review"}]} =
                 tool(url, "reviewer", "mesh_inbox")

        assert %{"status" => "accepted"} =
                 tool(url, "reviewer", "reply", %{reply_token: token, payload: "approved"})

        assert %{"messages" => [%{"msg_id" => ^id, "payload" => "approved"}]} =
                 tool(url, "coder", "mesh_inbox")

        assert %{"acknowledged" => 1} = tool(url, "coder", "ack", %{msg_ids: [id]})
        assert %{"messages" => []} = tool(url, "coder", "mesh_inbox")

        assert {404, %{"error" => %{"code" => -32004}}} =
                 rpc(
                   url,
                   "coder",
                   TestSupport.rpc("service_call", %{service: "reviewer", payload: "review"})
                 )
      end

      test "opt-in service_call uses attested specialists and reports capacity", %{opts: opts} do
        url = start_control(opts[:endpoint], service_pool: true)

        assert {200, %{"result" => %{"tools" => tools}}} =
                 rpc(url, "coder", %{jsonrpc: "2.0", id: 1, method: "tools/list"})

        assert %{
                 "name" => "service_call",
                 "inputSchema" => %{"required" => ["service", "payload"]}
               } =
                 List.last(tools)

        tool(url, "coder", "attach")
        tool(url, "foreign", "attach")
        args = %{service: "reviewer", payload: "review", timeout_s: 30}
        call = TestSupport.rpc("service_call", args)
        assert {404, %{"error" => %{"code" => -32004}}} = rpc(url, "coder", call)

        tool(url, "reviewer", "attach")

        assert %{"worker_actor_id" => "reviewer", "ask_id" => _} =
                 tool(url, "coder", "service_call", args)

        assert {429, %{"error" => %{"code" => -32029}}} = rpc(url, "coder", call)
        assert %{"messages" => [%{"payload" => "review"}]} = tool(url, "reviewer", "mesh_inbox")
      end
    end
  end

  defp start_control(addr, options \\ []) do
    adapter = %{transport: :grpc, endpoint: addr}

    {:ok, config} =
      Config.validate(%{
        adapters: %{runtime: adapter, provisioner: adapter},
        extensions: %{service_pool: %{enabled: options[:service_pool] || false}}
      })

    policy = %{version: 1, tenants: %{"t1" => TestSupport.policy().tenants["t"]}}

    opts =
      Mesh.Supervisor.names(__MODULE__) ++
        [config: config, initial_policy: policy, port: 0, max_inflight_per_worker: 1]

    sup = start_supervised!({Mesh.Supervisor, opts})

    assert {:ok, %{actor_uid: "uid-coder", activation_id: "run-coder"}} =
             Mesh.Provisioner.ensure_actor("t1", "uid-coder", "client", opts)

    {{Bandit, _}, listener, _, _} =
      Enum.find(Supervisor.which_children(sup), &match?({{Bandit, _}, _, _, _}, &1))

    {:ok, {_, port}} = ThousandIsland.listener_info(listener)
    start_supervised!({Finch, name: __MODULE__.Client})
    "http://127.0.0.1:#{port}/mcp"
  end

  defp tool(url, token, name, args \\ %{}) do
    assert {200, %{"result" => %{"structuredContent" => result}}} =
             rpc(url, token, TestSupport.rpc(name, args))

    result
  end

  defp rpc(url, token, body) do
    headers = [{"content-type", "application/json"}, {"x-mesh-authorization", "Bearer " <> token}]
    request = Finch.build(:post, url, headers, Jason.encode!(body))
    assert {:ok, response} = Finch.request(request, __MODULE__.Client)
    {response.status, Jason.decode!(response.body)}
  end

  defp fixture do
    coder = actor("t1", "coder", "client")
    reviewer = %{actor("t1", "reviewer", "reviewer") | parked: true}
    foreign = actor("t2", "foreign", "reviewer")

    expired =
      actor("t1", "expired", "client")
      |> Map.delete(:expires_in_seconds)
      |> Map.put(:expires_at_unix, 1)

    %{
      tokens: %{coder: coder, reviewer: reviewer, foreign: foreign, expired: expired},
      routes: %{"web" => route(coder, "web"), "foreign-web" => route(foreign, "foreign-web")}
    }
  end

  defp actor(tenant, id, zone) do
    %{
      tenant_id: tenant,
      actor_id: id,
      zone: zone,
      groups: ["team"],
      expires_in_seconds: 300,
      attested_topics:
        if(zone == "reviewer",
          do: [%{kind: "service", key: "reviewer"}],
          else: [%{kind: "role", key: id}]
        ),
      actor_uid: "uid-" <> id,
      activation_id: "run-" <> id,
      runtime_ref: "runtime-" <> id,
      session_epoch: 42,
      upstream_url: "http://127.0.0.1:8080",
      parked: false
    }
  end

  defp route(actor, id) do
    actor
    |> Map.take([:tenant_id, :actor_uid, :activation_id, :zone, :upstream_url])
    |> Map.put(:route_id, id)
  end
end
