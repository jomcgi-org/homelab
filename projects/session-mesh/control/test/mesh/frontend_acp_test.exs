defmodule Mesh.FrontendACPTest do
  use ExUnit.Case, async: true
  alias Mesh.Adapter.ProvisionerStub
  alias Mesh.Frontend.ACP
  alias Mesh.{Provisioner, RouteSync, TestSupport}

  setup do
    %{opts: opts} = ctx = TestSupport.mesh(__MODULE__)

    start_supervised!(
      {RouteSync,
       name: opts[:route_sync],
       route_table: opts[:route_table],
       pg: opts[:pg],
       named_routes: %{enabled: true}}
    )

    stub = start_supervised!({ProvisionerStub, name: nil, delay_ms: 40})

    provisioner =
      start_supervised!(
        {Provisioner, name: nil, adapter: ProvisionerStub, adapter_opts: [server: stub]}
      )

    start_supervised!(
      {ACP,
       name: opts[:acp],
       provisioner: provisioner,
       actor_resolver: fn tenant, uid ->
         {:ok, %{tenant_id: tenant, actor_uid: uid, zone: "reviewer"}}
       end,
       policy_table: opts[:table],
       route_sync: opts[:route_sync],
       route_table: opts[:route_table]}
    )

    opts =
      Keyword.merge(opts,
        target_zone: "reviewer",
        route_id: "web",
        actor_pid: self(),
        subscriber_pid: self()
      )

    Map.merge(ctx, %{opts: opts, stub: stub, provisioner: provisioner})
  end

  test "the same user thread restores on act-2 and retains turns and replies", ctx do
    opts = ctx.opts
    assert {:ok, id} = ACP.open_thread(ctx.a, "app", opts)

    assert {:ok, %{turn_id: first, activation_id: "act-1", queued: false}} =
             ACP.send_prompt(ctx.a, id, "one", opts)

    assert_receive {:acp_prompt, ^id, %{turn_id: ^first, prompt: "one"}}
    assert {:ok, _} = ACP.suspend_thread_actor(id, opts)
    assert {:ok, %{suspended: true}} = ACP.get_thread(ctx.a, id, opts)

    assert {:ok, %{turn_id: second, activation_id: "act-2", queued: true}} =
             ACP.send_prompt(ctx.a, id, "two", opts)

    assert_receive {:acp_prompt, ^id, %{turn_id: ^second, prompt: "two", activation_id: "act-2"}}
    assert :ok = ACP.deliver_reply(id, first, "late reply", opts)
    assert_receive {:acp_reply, ^id, ^first, "late reply"}

    assert {:ok,
            %{
              actor_uid: "app",
              suspended: false,
              activation_id: "act-2",
              turns: [%{turn_id: ^first}, %{turn_id: ^second}],
              replies: [%{turn_id: ^first, payload: "late reply"}]
            }} =
             ACP.get_thread(ctx.a, id, opts)

    assert ProvisionerStub.ensure_count(ctx.stub, {"t", "app"}) == 2
    assert ProvisionerStub.suspend_count(ctx.stub, {"t", "app"}) == 1
  end

  test "one actor restore flushes a burst once in admission order across threads", ctx do
    opts = ctx.opts
    {:ok, id} = ACP.open_thread(ctx.a, "app", opts)
    {:ok, other} = ACP.open_thread(ctx.a, "app", opts)
    {:ok, _} = ACP.suspend_thread_actor(other, opts)
    # Requests from a single process reach the server in FIFO order.
    requests =
      for i <- 1..10 do
        :gen_server.send_request(opts[:acp], {:user, ctx.a, id, {:prompt, i}})
      end

    assert {:ok, %{activation_id: "act-2", flushed: 10}} = ACP.resume_thread_actor(other, opts)

    for {request, i} <- Enum.with_index(requests, 1) do
      assert {:reply, {:ok, %{queued: true, activation_id: "act-2"}}} =
               :gen_server.receive_response(request, 1000)

      assert_receive {:acp_prompt, ^id, turn}
      assert turn.prompt == i
    end

    refute_receive {:acp_prompt, _, _}, 10
    assert ProvisionerStub.ensure_count(ctx.stub, {"t", "app"}) == 2
  end

  test "tenant, principal and policy checks run before provisioning", ctx do
    opts = ctx.opts

    assert {:error, :not_found} =
             ACP.open_thread(ctx.a, "app", Keyword.put(opts, :target_tenant_id, "other"))

    assert {:error, :not_found} = ACP.open_thread(ctx.b, "app", opts)
    assert ProvisionerStub.ensure_count(ctx.stub, {"t", "app"}) == 0
    {:ok, id} = ACP.open_thread(ctx.a, "app", opts)

    for stranger <- [ctx.foreign, TestSupport.principal("other", "client")] do
      assert {:error, :not_found} = ACP.get_thread(stranger, id, opts)
      assert {:error, :not_found} = ACP.send_prompt(stranger, id, "denied", opts)
    end
  end

  test "a revocation cuts the stream before a blocked wake returns", ctx do
    opts = ctx.opts
    {:ok, id} = ACP.open_thread(ctx.a, "app", opts)
    {:ok, _} = ACP.suspend_thread_actor(id, opts)
    :ok = :sys.suspend(ctx.provisioner)

    request = :gen_server.send_request(opts[:acp], {:user, ctx.a, id, {:prompt, "pending"}})

    try do
      # FIFO call confirms that the frontend accepted the prompt.
      assert {:ok, %{suspended: true}} = ACP.get_thread(ctx.a, id, opts)
      {:ok, _} = RouteSync.revoke_route("t", "web", opts)
      assert_receive {:acp_revoked, ^id, :route}, 500
    after
      :sys.resume(ctx.provisioner)
    end

    assert {:reply, {:error, :not_found}} = :gen_server.receive_response(request, 1_000)
    refute_receive {:acp_prompt, ^id, _}, 10
  end

  test "a published route cannot be rebound to another actor, tenant or zone", ctx do
    route = %{
      route_id: Mesh.Ingress.Hostname.mint_route_id(),
      tenant_id: "t",
      shard: "dev",
      owner_actor_uid: "app",
      owner_zone: "restricted"
    }

    assert {:ok, _} = RouteSync.put_route(route, ctx.opts)
    opts = Keyword.put(ctx.opts, :route_id, route.route_id)
    assert {:error, :not_found} = ACP.open_thread(ctx.a, "app", opts)
    assert {:error, :not_found} = ACP.open_thread(ctx.a, "other", opts)
    assert {:error, :not_found} = ACP.open_thread(%{ctx.a | tenant_id: "other"}, "app", opts)
    assert ProvisionerStub.ensure_count(ctx.stub, {"t", "app"}) == 0
  end

  test "a rebind of an alias ends the threads with its previous actor only", ctx do
    alias_of = fn uid ->
      %{route_id: "preview", tenant_id: "t", owner_actor_uid: uid, owner_zone: "reviewer"}
    end

    {:ok, _} = RouteSync.put_named_route(alias_of.("app"), ctx.opts)
    {:ok, other} = ACP.open_thread(ctx.a, "app", ctx.opts)
    opts = Keyword.put(ctx.opts, :route_id, "preview")
    assert {:ok, id} = ACP.open_thread(ctx.a, "app", opts)

    # An update of the same binding changes nothing for the thread.
    {:ok, _} = RouteSync.put_named_route(Map.put(alias_of.("app"), :activation_id, "next"), opts)
    refute_receive {:acp_revoked, _, _}, 50

    {:ok, _} = RouteSync.rebind_named_route(alias_of.("app-2"), opts)
    assert_receive {:acp_revoked, ^id, :rebound}, 500
    assert {:error, :not_found} = ACP.get_thread(ctx.a, id, opts)
    assert {:error, :not_found} = ACP.open_thread(ctx.a, "app", opts)
    assert {:ok, _} = ACP.get_thread(ctx.a, other, ctx.opts)
  end

  test "an alias that moved away and back ends the thread of the old binding", ctx do
    alias_of = fn uid ->
      %{route_id: "preview", tenant_id: "t", owner_actor_uid: uid, owner_zone: "reviewer"}
    end

    {:ok, _} = RouteSync.put_named_route(alias_of.("app"), ctx.opts)
    opts = Keyword.put(ctx.opts, :route_id, "preview")
    {:ok, id} = ACP.open_thread(ctx.a, "app", opts)
    {:ok, %{turn_id: turn}} = ACP.send_prompt(ctx.a, id, "one", opts)

    # Both notices wait, so the server sees only the last binding.
    :ok = :sys.suspend(opts[:acp])
    {:ok, _} = RouteSync.rebind_named_route(alias_of.("app-2"), opts)
    {:ok, _} = RouteSync.rebind_named_route(alias_of.("app"), opts)
    :ok = :sys.resume(opts[:acp])

    assert_receive {:acp_revoked, ^id, :rebound}, 500
    assert {:error, :not_found} = ACP.get_thread(ctx.a, id, opts)
    assert {:error, :not_found} = ACP.deliver_reply(id, turn, "late", opts)
    refute_receive {:acp_reply, _, _, _}, 10
    assert {:ok, _} = ACP.open_thread(ctx.a, "app", opts)
  end

  test "a thread checks its binding also when no notice arrived", ctx do
    alias_of = fn uid ->
      %{route_id: "preview", tenant_id: "t", owner_actor_uid: uid, owner_zone: "reviewer"}
    end

    {:ok, _} = RouteSync.put_named_route(alias_of.("app"), ctx.opts)
    opts = Keyword.put(ctx.opts, :route_id, "preview")
    {:ok, id} = ACP.open_thread(ctx.a, "app", opts)
    {:ok, %{turn_id: turn}} = ACP.send_prompt(ctx.a, id, "one", opts)

    # Without subscribers, RouteSync sends no notice.
    :sys.replace_state(opts[:route_sync], &%{&1 | subscribers: %{}})
    {:ok, _} = RouteSync.rebind_named_route(alias_of.("app-2"), opts)
    {:ok, _} = RouteSync.rebind_named_route(alias_of.("app"), opts)

    assert {:error, :not_found} = ACP.get_thread(ctx.a, id, opts)
    assert {:error, :not_found} = ACP.send_prompt(ctx.a, id, "two", opts)
    assert {:error, :not_found} = ACP.deliver_reply(id, turn, "late", opts)
    refute_receive {:acp_reply, _, _, _}, 10
  end

  for reason <- [:route, :principal, :tenant] do
    @tag reason: reason
    test "#{reason} revocation terminates the stream and blocks later replies", ctx do
      opts = ctx.opts
      {:ok, id} = ACP.open_thread(ctx.a, "app", opts)
      {:ok, %{turn_id: turn}} = ACP.send_prompt(ctx.a, id, "one", opts)
      reason = ctx.reason

      case reason do
        :route -> RouteSync.revoke_route("t", "web", opts)
        :principal -> RouteSync.revoke_principal("t", "uid-a", opts)
        :tenant -> RouteSync.kill_tenant("t", opts)
      end

      assert_receive {:acp_revoked, ^id, ^reason}, 500
      assert {:error, :not_found} = ACP.deliver_reply(id, turn, "denied", opts)
      assert {:error, :not_found} = ACP.get_thread(ctx.a, id, opts)
      assert {:error, :not_found} = ACP.open_thread(ctx.a, "app", opts)
      refute_receive {:acp_reply, _, _, _}, 10
    end
  end
end
