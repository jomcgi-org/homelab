defmodule Mesh.RateLeaseTest do
  use ExUnit.Case, async: true
  alias Mesh.RateLease

  setup do
    clock = :atomics.new(1, [])
    pid = start_supervised!({RateLease, name: nil, clock: fn -> :atomics.get(clock, 1) end})
    %{opts: [server: pid], clock: clock}
  end

  test "even shares rebalance, and a lease renewal cannot refill a spent window", %{
    opts: opts,
    clock: clock
  } do
    :ok = RateLease.configure_quota(:requests, 90, opts)
    nodes = [a: 1, b: 2, c: 3]

    for {node, demand} <- nodes do
      assert {:ok, _} = RateLease.acquire_lease(:requests, node, demand, opts)
    end

    for {node, demand} <- nodes do
      assert {:ok, %{grant: 30.0, ttl_ms: 20_000}} =
               RateLease.acquire_lease(:requests, node, demand, opts)

      assert :ok = RateLease.consume(:requests, node, 30, opts)
      assert {:ok, _} = RateLease.acquire_lease(:requests, node, demand, opts)
      assert {:error, :rate_limited} = RateLease.consume(:requests, node, 1, opts)
    end

    :atomics.put(clock, 1, 1000)
    assert :ok = RateLease.consume(:requests, :a, 30, opts)
  end

  test "three coordinators share one window even when demand changes", %{clock: clock} do
    scope = __MODULE__.Coordinators
    start_supervised!(%{id: scope, start: {:pg, :start_link, [scope]}})

    replicas =
      for id <- 1..3 do
        opts = [name: nil, pg: scope, clock: fn -> :atomics.get(clock, 1) end]
        start_supervised!({RateLease, opts}, id: {:replica, id})
      end

    [first, second, third] = replicas
    assert Enum.sort(:pg.get_members(scope, :mesh_rate_lease_coordinators)) == Enum.sort(replicas)
    assert :ok = RateLease.configure_quota(:region, 90, server: third)

    for pid <- replicas do
      assert {:ok, _} = RateLease.acquire_lease(:region, pid, 1, server: pid)
    end

    for pid <- replicas do
      assert {:ok, %{grant: 30.0}} = RateLease.acquire_lease(:region, pid, 1, server: pid)
      assert :ok = RateLease.consume(:region, pid, 30, server: pid)
      assert {:error, :rate_limited} = RateLease.consume(:region, pid, 1, server: first)
    end

    assert :ok = RateLease.configure_quota(:region, 90, server: second)
    assert {:error, :rate_limited} = RateLease.consume(:region, first, 1, server: third)
    :atomics.put(clock, 1, 20_000)
    assert :ok = RateLease.expire_leases(server: third)
    assert {:error, :lease_expired} = RateLease.consume(:region, first, 1, server: second)

    assert {:ok, %{grant: 90.0}} = RateLease.acquire_lease(:region, first, 1, server: first)
    assert :ok = RateLease.consume(:region, first, 90, server: second)
    assert {:ok, _} = RateLease.acquire_lease(:region, third, 1, server: third)
    assert {:error, :rate_limited} = RateLease.consume(:region, third, 1, server: third)
  end

  test "a configured cluster cannot grant leases before discovery" do
    scope = __MODULE__.ColdStart
    start_supervised!(%{id: scope, start: {:pg, :start_link, [scope]}})
    options = [name: nil, pg: scope, expected_cluster_size: 3]
    first = start_supervised!({RateLease, options}, id: :first)
    assert {:error, :quorum_lost} = RateLease.acquire_lease(:q, :a, 1, server: first)
    assert {:error, :lease_expired} = RateLease.consume(:q, :a, 1, server: first)

    second = start_supervised!({RateLease, options}, id: :second)
    assert :ok = RateLease.configure_quota(:q, 10, server: second)
    assert {:ok, _} = RateLease.acquire_lease(:q, :a, 1, server: first)
  end

  test "weighted wake grants use the active demand sum", %{opts: opts} do
    :ok =
      RateLease.configure_quota(
        :wake,
        60,
        opts ++ [unit_kind: :wake_per_sec, mode: :demand_weighted]
      )

    nodes = [a: 1, b: 2, c: 3]
    for {id, weight} <- nodes, do: RateLease.acquire_lease(:wake, id, weight, opts)

    grants =
      for {id, weight} <- nodes do
        assert {:ok, lease} = RateLease.acquire_lease(:wake, id, weight, opts)
        lease.grant
      end

    assert grants == [10, 20, 30]
    assert Enum.sum(grants) <= 60
  end

  test "TTL fails closed at the deadline even before the sweep", %{opts: opts, clock: clock} do
    :ok = RateLease.configure_quota(:q, 20, opts)
    {:ok, lease} = RateLease.acquire_lease(:q, :a, 1, opts)
    :atomics.put(clock, 1, lease.expires_at_ms - 1)
    assert {:ok, %{grant: 10.0}} = RateLease.acquire_lease(:q, :b, 1, opts)
    :atomics.put(clock, 1, lease.expires_at_ms)
    assert {:error, :lease_expired} = RateLease.consume(:q, :a, 1, opts)
    :ok = RateLease.expire_leases(opts)
    assert :ok = RateLease.consume(:q, :b, 20, opts)
  end

  test "MESH-10 rejects finite units and unknown dimensions", %{opts: opts} do
    for kind <- ~w(customer_credits execution_budget provider_cash_exposure usd) do
      assert {:error, :finite_spend_forbidden} =
               RateLease.configure_quota(:q, 10, opts ++ [unit_kind: kind])
    end

    assert {:error, :finite_spend_forbidden} =
             RateLease.configure_quota(:execution_budget, 10, opts)

    for finite <-
          ~w(customer_credits execution_budget provider_cash_exposure)a ++
            ~w(customer_credits execution_budget provider_cash_exposure) do
      assert {:stop, :finite_spend_forbidden} = RateLease.init(initial_quotas: [{finite, 10}])
    end

    assert {:stop, :invalid_lease_options} = RateLease.init(initial_quotas: [req_per_sec: 0])
    assert {:stop, :invalid_lease_options} = RateLease.init(initial_quotas: :invalid)
  end

  test "rolling quota decrease takes precedence over surviving peers and preserves usage" do
    start_supervised!(%{id: :rolling_pg, start: {:pg, :start_link, [__MODULE__.RollingPG]}})
    clock = :atomics.new(1, [])
    :atomics.put(clock, 1, 5_000)
    tick = fn -> :atomics.get(clock, 1) end

    common = [pg: __MODULE__.RollingPG, clock: tick, expected_cluster_size: 2]

    _old_a =
      start_supervised!(
        {RateLease, [name: __MODULE__.RollA, initial_quotas: [req_per_sec: 1_000]] ++ common},
        id: :roll_a
      )

    _old_b =
      start_supervised!(
        {RateLease, [name: __MODULE__.RollB, initial_quotas: [req_per_sec: 1_000]] ++ common},
        id: :roll_b
      )

    opts_a = [rate_lease: __MODULE__.RollA]
    assert {:ok, _} = RateLease.acquire_lease(:req_per_sec, :holder, 1, opts_a)
    assert :ok = RateLease.consume(:req_per_sec, :holder, 60, opts_a)

    # Rolling restart: replace RollB with the lower 100 req/s limit while RollA is live.
    stop_supervised!(:roll_b)

    _new_b =
      start_supervised!(
        {RateLease, [name: __MODULE__.RollB, initial_quotas: [req_per_sec: 100]] ++ common},
        id: :roll_b
      )

    # Sync cast reaches RollA while preserving the 60 already consumed in this window.
    _ = :sys.get_state(__MODULE__.RollA)
    assert {:error, :rate_limited} = RateLease.consume(:req_per_sec, :holder, 41, opts_a)
    assert :ok = RateLease.consume(:req_per_sec, :holder, 40, opts_a)

    # Finish rolling restart: replace RollA with 100 req/s as well.
    stop_supervised!(:roll_a)

    _new_a =
      start_supervised!(
        {RateLease, [name: __MODULE__.RollA, initial_quotas: [req_per_sec: 100]] ++ common},
        id: :roll_a
      )

    assert :sys.get_state(__MODULE__.RollA).quotas[:req_per_sec].rate == 100
    assert :sys.get_state(__MODULE__.RollB).quotas[:req_per_sec].rate == 100
  end

  test "restarted isolated OptInSup RateLease boots with configured floor and refuses grants" do
    config =
      Mesh.Config.default()
      |> put_in([Access.key!(:http), :enabled], false)
      |> put_in([Access.key!(:extensions), :rate_lease, :enabled], true)

    opts =
      Mesh.Supervisor.names(__MODULE__.IsolatedRestart) ++
        [config: config, expected_cluster_size: 3]

    start_supervised!({Mesh.Supervisor, opts})
    assert {:error, :quorum_lost} = RateLease.acquire_lease(:req_per_sec, :solo, 1, opts)
    assert {:error, :lease_expired} = RateLease.consume(:req_per_sec, :solo, 1, opts)
  end
end

defmodule Mesh.RateLeasePartitionTest do
  use ExUnit.Case, async: false
  alias Mesh.RateLease

  test "a 2+1 split fences the old leader and restores membership on reconnect" do
    {_, 0} = System.cmd("epmd", ["-daemon"], env: [{"ERL_EPMD_ADDRESS", "127.0.0.1"}])
    cookie = :crypto.strong_rand_bytes(24) |> Base.url_encode64() |> String.to_charlist()
    key = {"test", :crypto.strong_rand_bytes(32)}
    [a, b, c] = peers = for label <- ~w(a b c), do: peer(label, cookie, key)
    for {x, y} <- [{a, b}, {b, c}, {a, c}], do: assert(remote(x, Node, :connect, [y.name]))
    for peer <- peers, do: wait_members(peer, 3)

    # The lowest node name owns the active lease before losing both links.
    assert a.name == Enum.min(Enum.map(peers, & &1.name))
    assert {:ok, %{grant: 90.0}} = remote(a, RateLease, :acquire_lease, [:req_per_sec, :old])
    for peer <- [b, c], do: assert(remote(a, Node, :disconnect, [peer.name]))
    wait_members(a, 1)
    for peer <- [b, c], do: wait_members(peer, 2)

    assert {:error, :lease_expired} = remote(a, RateLease, :consume, [:req_per_sec, :old])
    for holder <- [:old, :new] do
      assert {:error, :quorum_lost} = remote(a, RateLease, :acquire_lease, [:req_per_sec, holder])
    end

    assert {:ok, %{grant: 90.0}} = remote(c, RateLease, :acquire_lease, [:req_per_sec, :live])
    assert {:error, :rate_limited} = remote(b, RateLease, :consume, [:req_per_sec, :live, 91])
    assert :ok = remote(c, RateLease, :consume, [:req_per_sec, :live, 90])
    assert {:error, :lease_expired} = remote(a, RateLease, :consume, [:req_per_sec, :old])

    for peer <- [b, c], do: assert(remote(a, Node, :connect, [peer.name]))
    for peer <- peers, do: wait_members(peer, 3)
    assert {:ok, _} = remote(a, RateLease, :acquire_lease, [:wake_per_sec, :recovered])
    assert :ok = remote(c, RateLease, :consume, [:wake_per_sec, :recovered])
  end

  # A stdio controller cannot inadvertently reconnect the isolated node.
  defp peer(label, cookie, key) do
    args =
      ~w(+S 2:2 -kernel connect_all false prevent_overlapping_partitions false dist_auto_connect never inet_dist_use_interface {127,0,0,1})c

    {:ok, control, name} =
      :peer.start(%{
        name: :peer.random_name(~c"rate_#{label}"),
        host: ~c"localhost",
        longnames: false,
        connection: :standard_io,
        args: args ++ [~c"-setcookie", cookie]
      })

    on_exit(fn -> if Process.alive?(control), do: :peer.stop(control) end)
    peer = %{control: control, name: name}
    :ok = remote(peer, :code, :add_paths, [:code.get_path()])
    {:ok, config} =
      Mesh.Config.validate(%{
        http: %{enabled: false},
        extensions: %{rate_lease: %{enabled: true, req_per_sec: 90}}
      })

    opts = [config: config, allow_insecure_dist: true, reply_key: key]
    :ok = remote(peer, Application, :put_env, [:session_mesh, :options, opts, [persistent: true]])
    {:ok, _} = remote(peer, Application, :ensure_all_started, [:session_mesh])
    peer
  end

  defp remote(peer, mod, fun, args), do: :peer.call(peer.control, mod, fun, args, 10_000)

  defp wait_members(peer, count, attempts \\ 200) do
    members = remote(peer, :pg, :get_members, [:mesh_pg, :mesh_rate_lease_coordinators])
    state = remote(peer, :sys, :get_state, [RateLease])

    if attempts > 0 and (length(members) != count or state.expected_cluster_size != 3) do
      Process.sleep(10)
      wait_members(peer, count, attempts - 1)
    else
      assert length(members) == count
      assert state.expected_cluster_size == 3
    end
  end
end
