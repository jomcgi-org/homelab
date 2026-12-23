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
  end
end
