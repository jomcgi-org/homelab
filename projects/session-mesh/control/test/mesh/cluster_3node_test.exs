defmodule Mesh.Cluster3NodeTest do
  use ExUnit.Case, async: false
  import Mesh.TestSupport
  alias Mesh.{Cluster, Config, MCP, Policy, Session, SessionSup}

  setup_all do
    unless Node.alive?() do
      {_, 0} = System.cmd("epmd", ["-daemon"], env: [{"ERL_EPMD_ADDRESS", "127.0.0.1"}])
      {:ok, _} = Node.start(:"mesh_test_#{System.pid()}@localhost", :shortnames)
      on_exit(fn -> Node.stop() end)
    end

    cookie = :crypto.strong_rand_bytes(24) |> Base.url_encode64() |> String.to_charlist()
    [a, b, c] = for label <- ~w(a b c), do: start_peer(label, cookie)
    %{a: a, b: b, c: c, nodes: [a, b, c]}
  end

  setup %{nodes: nodes, a: a, b: b, c: c} = ctx do
    config = put_in(Config.default().http.enabled, false)
    config =
      if ctx[:tmp_dir] do
        put_in(config.adapters.mailbox_store, %{config.adapters.mailbox_store | backend: :disk,
          data_dir: ctx.tmp_dir})
      else
        config
      end

    opts = [config: config]

    boot =
      opts ++
        [
          allow_insecure_dist: true,
          initial_policy: policy(),
          grace_ms: 5_000,
          reply_key: {"test", :crypto.strong_rand_bytes(32)}
        ]

    for peer <- nodes do
      :ok =
        rpc_call(peer, Application, :put_env, [:session_mesh, :options, boot, [persistent: true]])

      {:ok, _} = rpc_call(peer, Application, :ensure_all_started, [:session_mesh])
      on_exit(fn -> rpc_call(peer, Application, :stop, [:session_mesh]) end)
    end

    for {x, y} <- [{a, b}, {b, c}, {a, c}], do: connect(x, y)

    %{
      opts: opts,
      client: principal("client", "client"),
      reviewer: principal("reviewer", "reviewer")
    }
  end

  @tag :tmp_dir
  test "WAKE-4 surviving replicas recover parked topics after JWT expiry and owner loss", ctx do
    %{a: a, b: b, c: c, client: client, reviewer: reviewer, opts: opts} = ctx
    origin = attach(c, client, 1)
    wait_owner(ctx.nodes, client, origin)
    short = %{reviewer | expires_at: DateTime.add(DateTime.utc_now(), 1)}
    owner = attach(a, short, 1)
    topic = %{"kind" => "repo", "key" => "src"}
    assert {200, _} = mcp(a, short, "set_topics", %{topics: [topic]}, opts)
    assert {200, _} = mcp(a, short, "park", %{grace_ms: 0}, opts)
    eventually(fn -> match?({:parked, %{suspend_at: nil}}, rpc_call(a, :sys, :get_state, [owner])) end)
    eventually(fn -> Mesh.Principal.expired?(short) end)
    assert {404, _} = mcp(a, short, "attach", %{}, opts)
    assert {200, %{result: %{structuredContent: %{peers: [%{actor_id: "reviewer"}]}}}} =
             mcp(c, client, "peers", %{topic: topic}, opts)

    # Kill the process before stopping the tree so the normal drain cannot hand it off.
    true = rpc_call(a, Process, :exit, [owner, :kill])
    :ok = rpc_call(a, Application, :stop, [:session_mesh])
    group = {:topic, "t", "repo", "src"}
    agreed_member([b, c], group)

    # Both survivors can load the row before one sees the other. An election then
    # keeps one session. A loader that answers has no load in flight, so the next
    # agreement is final.
    for peer <- [b, c] do
      [loader] = rpc_call(peer, :pg, :get_local_members, [:mesh_pg, Mesh.ParkedLoader])
      rpc_call(peer, :sys, :get_state, [loader])
    end

    restored = agreed_member([b, c], group)
    wait_owner([b, c], reviewer, restored)
    assert {:ok, %{state: :parked, principal: ^short}} = rpc_call(c, Session, :info, [restored])
    assert {200, _} = mcp(c, client, "ask", %{target: "reviewer", payload: "work"}, opts)
    assert {200, _} = mcp(b, client, "notify", %{target: "reviewer", payload: "more"}, opts)
    eventually(fn -> match?({:ok, %{wake: :sent}}, rpc_call(c, Session, :info, [restored])) end)
    assert [{"t", "uid-reviewer", "first"}] ==
             Enum.flat_map([b, c], &rpc_call(&1, Mesh.Adapter.Stub, :wakes, [Mesh.Adapter.Stub]))
    fresh = put_in(reviewer.runtime_binding.activation_id, "next")
    host = Enum.find([b, c], &(&1.name == node(restored)))
    assert ^restored = attach(host, fresh, 2)
    assert {:ok, %{state: :attached, principal: ^fresh}} = rpc_call(c, Session, :info, [restored])
    assert {:ok, [%{payload: "work"}, %{payload: "more"}]} = inbox(c, restored)
  end

  test "the default membership policy rejects plaintext distribution", %{a: a} do
    assert {:stop, :insecure_distribution} = rpc_call(a, Cluster, :init, [[]])
  end

  test "a newer attachment inherits messages, pending asks, consumed IDs and discovery", ctx do
    %{a: a, b: b, c: c, client: client, reviewer: reviewer, opts: opts} = ctx
    old = attach(a, client, 1)
    responder = attach(c, reviewer, 1)
    wait_owner(ctx.nodes, client, old)
    wait_owner(ctx.nodes, reviewer, responder)

    assert {:error, :not_found} =
             rpc_call(b, SessionSup, :attach, [
               put_in(client.runtime_binding.actor_uid, "different")
             ])

    assert {:error, :not_found} =
             rpc_call(b, SessionSup, :attach, [%{client | actor_id: "different"}])

    {:ok, %{route_id: route}} = rpc_call(a, Session, :expose, [old, %{endpoint: "web"}])
    {:ok, _} = rpc_call(a, Session, :set_topics, [old, [%Mesh.Topic{kind: "repo", key: "src"}]])

    for payload <- ~w(first second) do
      assert {:ok, _} =
               rpc_call(a, Session, :ask, [old, client, reviewer.actor_id, payload, opts])
    end

    assert {:ok, [%{reply_to: first}, %{reply_to: second}]} = inbox(c, responder)
    assert {:ok, :accepted} = rpc_call(c, Session, :reply, [reviewer, first, "one", opts])
    {:attached, data} = rpc_call(a, :sys, :get_state, [old])

    snapshot =
      Map.take(data, [:principal, :session_epoch, :topics, :pending, :consumed, :inbox, :routes])

    winner = attach(b, client, 2)
    wait_owner(ctx.nodes, client, winner)
    assert {:ok, %{state: :superseded, forward_to: ^winner}} = rpc_call(a, Session, :info, [old])
    assert {:ok, [%{payload: "one"}]} = inbox(a, old)
    assert {:ok, ^winner} = rpc_call(b, SessionSup, :lookup, [{:route, "t", route}, opts])
    assert {:ok, %{topics: [%{kind: "repo"}], bytes: 3}} = rpc_call(b, Session, :info, [winner])
    assert {:ok, :replayed} = rpc_call(c, Session, :reply, [reviewer, first, "one", opts])
    assert {:ok, :accepted} = rpc_call(c, Session, :reply, [reviewer, second, "two", opts])

    # A repeated transfer must neither duplicate the first answer nor reopen the second ask.
    assert {:ok, ^winner} =
             rpc_call(b, SessionSup, :adopt_local_handoff, [
               Map.put(snapshot, :state, :attached),
               []
             ])

    assert {:ok, :replayed} = rpc_call(c, Session, :reply, [reviewer, second, "two", opts])
    assert {:ok, [%{msg_id: id, payload: "one"}, %{payload: "two"}]} = inbox(b, winner)
    assert {:ok, 1} = rpc_call(a, Session, :ack, [old, id])
    assert {:ok, [%{payload: "two"}]} = inbox(b, winner)

    # The parked node sorts later by name. State rank must take precedence.
    :ok = rpc_call(c, Session, :park, [responder])
    active = attach(a, reviewer, 1)
    wait_owner(ctx.nodes, reviewer, active)

    assert {:ok, %{peers: [%{actor_id: "reviewer"}]}} =
             rpc_call(c, MCP, :call, [client, "peers", %{}, opts])
  end

  test "discovery fails in both directions while the owner revokes a grant", ctx do
    %{a: a, b: b, c: c, client: client, reviewer: reviewer, opts: opts} = ctx
    owner = attach(a, client, 1)
    peer = attach(b, reviewer, 1)
    wait_owner(ctx.nodes, client, owner)
    wait_owner(ctx.nodes, reviewer, peer)
    assert {200, %{result: %{structuredContent: %{peers: [%{actor_id: "reviewer"}]}}}} =
             mcp(c, client, "peers", %{}, opts)

    removed = put_in(%{policy() | version: 2}, [:tenants, "t", :rules], [])
    {:ok, _} = rpc_call(b, Policy, :reload, [removed])

    for {source, target} <- [{a, peer}, {b, owner}] do
      assert {:error, :policy_lagging} = rpc_call(source, Session, :discover, [target, opts])
      assert {503, %{error: %{code: -32053, message: "policy_lagging"}}} =
               mcp(source, client, "peers", %{}, opts)
    end

    assert {503, _} = mcp(c, client, "peers", %{topic: %{kind: "role", key: "reviewer"}}, opts)
    for source <- [a, c], do: assert({:ok, _} = rpc_call(source, Policy, :reload, [removed]))
    assert {200, %{result: %{structuredContent: %{peers: []}}}} = mcp(c, client, "peers", %{}, opts)
  end

  test "newer policy rejects unary calls at the lagging owner until reload", ctx do
    %{a: a, b: b, client: client, reviewer: reviewer, opts: opts} = ctx
    owner = attach(a, client, 1)
    responder = attach(b, reviewer, 1)
    wait_owner(ctx.nodes, reviewer, responder)
    {:ok, %{route_id: route}} = rpc_call(b, Session, :expose, [responder, %{endpoint: "web"}])
    v2 = %{policy() | version: 2}
    {:ok, _} = rpc_call(a, Policy, :reload, [v2])

    assert {:error, :policy_lagging} =
             rpc_call(a, Session, :route, [responder, route, client, opts])

    assert {:error, :policy_lagging} =
             rpc_call(a, Session, :ask, [owner, client, "reviewer", "q", opts])

    assert {:error, :policy_lagging} =
             rpc_call(a, Session, :notify, [client, "reviewer", "n", opts])

    for tool <- ~w(ask notify) do
      assert {503, %{error: %{code: -32053, message: "policy_lagging"}}} =
               mcp(a, client, tool, %{target: "reviewer", payload: "blocked"}, opts)
    end

    for {tool, args} <- [
          {"mesh_inbox", %{}},
          {"ack", %{msg_ids: ["x"]}},
          {"set_topics", %{topics: []}},
          {"expose", %{endpoint: "web"}},
          {"unexpose", %{route_id: route}}
        ] do
      assert {503, %{error: %{code: -32053, message: "policy_lag"}}} =
               mcp(a, reviewer, tool, args, opts)
    end

    assert {:ok, []} = inbox(b, responder)
    {:ok, _} = rpc_call(b, Policy, :reload, [v2])
    assert {:ok, _} = rpc_call(a, Session, :notify, [client, "reviewer", "n", opts])
    assert {:ok, _} = rpc_call(a, Session, :ask, [owner, client, "reviewer", "q", opts])
    assert {:ok, [%{payload: "n"}, %{payload: "q", reply_to: reply}]} = inbox(b, responder)
    v3 = %{v2 | version: 3}
    {:ok, _} = rpc_call(b, Policy, :reload, [v3])
    assert {:error, :policy_lagging} = rpc_call(b, Session, :reply, [reviewer, reply, "ok", opts])
    {:ok, _} = rpc_call(a, Policy, :reload, [v3])
    assert {:ok, :accepted} = rpc_call(b, Session, :reply, [reviewer, reply, "ok", opts])
  end

  @tag timeout: 100_000
  test "a 60 s partition and single-link loss converge without duplicate deliveries", ctx do
    %{a: a, b: b, c: c, client: client, opts: opts} = ctx

    for mode <- [:partition, :single_link] do
      actor = principal(Atom.to_string(mode), "reviewer")
      if mode == :partition, do: disconnect(b, c)
      disconnect(a, b)
      expected = if mode == :partition, do: [], else: [c.name]
      eventually(fn -> rpc_call(b, Node, :list, []) == expected end)
      assert rpc_call(a, Node, :list, []) == [c.name]

      old = attach(a, actor, 1)
      winner = attach(b, actor, 2)

      for {peer, payload} <- [{a, "left"}, {b, "right"}] do
        assert {:ok, _} =
                 rpc_call(peer, Session, :notify, [client, actor.actor_id, payload, opts])
      end

      if mode == :partition, do: Process.sleep(60_000)
      assert rpc_call(b, Node, :list, []) == expected
      assert {:ok, [%{payload: "left"}]} = inbox(a, old)
      assert {:ok, [%{payload: "right"}]} = inbox(b, winner)
      connect(a, b)
      if mode == :partition, do: connect(b, c)
      wait_owner(ctx.nodes, actor, winner)
      assert {:ok, messages} = inbox(b, winner)
      assert Enum.sort(Enum.map(messages, & &1.payload)) == ["left", "right"]
      assert length(Enum.uniq_by(messages, & &1.msg_id)) == 2
    end
  end

  test "a pending ask remains consumable once after the requesting node stops", ctx do
    %{a: a, b: b, c: c, client: client, reviewer: reviewer, opts: opts} = ctx
    owner = attach(a, client, 7)
    responder = attach(b, reviewer, 1)
    wait_owner(ctx.nodes, reviewer, responder)

    assert {:ok, %{ask_id: id}} =
             rpc_call(a, Session, :ask, [owner, client, "reviewer", "q", opts])

    assert {:ok, [%{reply_to: token}]} = inbox(b, responder)
    :ok = rpc_call(a, Session, :park, [owner])

    assert {:ok, %{handed_off: 1, failed: 0, target_nodes: [target]}} =
             rpc_call(a, Cluster.Drain, :drain, [[targets: [c.name]]])

    assert target == c.name
    assert {:ok, %{state: :draining, forward_to: adopted}} = rpc_call(a, Session, :info, [owner])
    assert node(adopted) == c.name
    assert {:ok, %{state: :parked, session_epoch: 7}} = rpc_call(c, Session, :info, [adopted])
    assert {:ok, []} = inbox(a, owner)
    :ok = rpc_call(a, Application, :stop, [:session_mesh])
    assert nil == rpc_call(a, Process, :whereis, [Mesh.Supervisor])
    wait_owner([b, c], client, adopted)

    assert {:ok, :accepted} = rpc_call(b, Session, :reply, [reviewer, token, "ok", opts])
    assert {:ok, :replayed} = rpc_call(b, Session, :reply, [reviewer, token, "ok", opts])
    assert {:error, :not_found} = rpc_call(b, Session, :reply, [reviewer, token, "changed", opts])

    assert {200, %{result: %{structuredContent: %{status: :replayed}}}} =
             mcp(b, reviewer, "reply", %{reply_token: token, payload: "ok"}, opts)

    assert {404, _} = mcp(b, reviewer, "reply", %{reply_token: token, payload: "changed"}, opts)
    assert {:ok, [%{msg_id: ^id, payload: "ok"}]} = inbox(c, adopted)
  end

  # The controller uses stdio. It cannot heal a partition by making an RPC.
  defp start_peer(label, cookie) do
    args =
      ~w(+S 2:2 -kernel connect_all false prevent_overlapping_partitions false dist_auto_connect never inet_dist_use_interface {127,0,0,1})c

    {:ok, control, name} =
      :peer.start(%{
        name: :peer.random_name(~c"mesh_#{label}"),
        host: ~c"localhost",
        longnames: false,
        connection: :standard_io,
        args: args ++ [~c"-setcookie", cookie]
      })

    on_exit(fn -> if Process.alive?(control), do: :peer.stop(control) end)
    peer = %{control: control, name: name}
    :ok = rpc_call(peer, :code, :add_paths, [:code.get_path()])
    peer
  end

  defp connect(a, b), do: assert(rpc_call(a, Node, :connect, [b.name]))
  defp disconnect(a, b), do: assert(rpc_call(a, Node, :disconnect, [b.name]))
  defp rpc_call(peer, module, fun, args), do: :peer.call(peer.control, module, fun, args, 10_000)

  defp attach(peer, actor, epoch) do
    {:ok, pid} = rpc_call(peer, SessionSup, :attach, [actor, [session_epoch: epoch]])
    pid
  end

  defp inbox(peer, pid), do: rpc_call(peer, Session, :mesh_inbox, [pid])

  defp mcp(peer, principal, tool, args, opts) do
    request = rpc(tool, args) |> Jason.encode!() |> Jason.decode!()
    rpc_call(peer, MCP, :handle, [request, principal, opts])
  end

  defp wait_owner(peers, actor, pid) do
    group = {:actor, actor.tenant_id, actor.actor_id}

    for peer <- peers do
      eventually(fn -> rpc_call(peer, :pg, :get_members, [:mesh_pg, group]) == [pid] end)
    end
  end

  # The only member of the group, on one of the peers and in the view of each.
  defp agreed_member(peers, group, attempts \\ 250) do
    views = for peer <- peers, uniq: true, do: rpc_call(peer, :pg, :get_members, [:mesh_pg, group])

    with [[pid]] <- views, true <- Enum.any?(peers, &(&1.name == node(pid))) do
      pid
    else
      _ when attempts > 0 ->
        Process.sleep(20)
        agreed_member(peers, group, attempts - 1)

      _ ->
        flunk("no agreed member of #{inspect(group)}: #{inspect(views)}")
    end
  end

  defp eventually(fun, attempts \\ 250)
  defp eventually(fun, 0), do: assert(fun.())

  defp eventually(fun, attempts) do
    unless fun.() do
      Process.sleep(20)
      eventually(fun, attempts - 1)
    end
  end
end
