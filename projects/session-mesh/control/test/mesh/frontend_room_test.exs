defmodule Mesh.FrontendRoomTest do
  use ExUnit.Case, async: true
  alias Mesh.Frontend.Room
  alias Mesh.{RouteSync, TestSupport}

  setup do
    %{opts: opts} = ctx = TestSupport.mesh(__MODULE__)

    start_supervised!(
      {RouteSync,
       name: opts[:route_sync],
       route_table: opts[:route_table],
       pg: opts[:pg],
       named_routes: %{enabled: true}}
    )

    start_supervised!(
      {Room,
       name: opts[:room],
       route_sync: opts[:route_sync],
       route_table: opts[:route_table],
       policy_table: opts[:table],
       max_rooms: 10,
       max_viewers_per_room: 5}
    )

    ctx
  end

  test "10 concurrent rooms deliver a burst to 50 viewers below 150 ms p99", ctx do
    rooms = for i <- 1..10, do: "room-#{i}"
    burst = 20

    viewers =
      for room <- rooms, reduce: [] do
        acc ->
          assert {:ok, _} = Room.create_room(ctx.b, room, ctx.opts)

          tasks =
            for i <- 1..5 do
              viewer = TestSupport.principal("#{room}-#{i}", "client")

              task =
                Task.async(fn ->
                  for expected <- 1..burst do
                    receive do
                      {:room_event, id, {n, start}} ->
                        elapsed = System.monotonic_time(:microsecond) - start
                        assert {id, n} == {room, expected}
                        elapsed
                    after
                      2_000 -> flunk("missing event #{expected} in #{room}")
                    end
                  end
                end)

              assert {:ok, _} = Room.join(viewer, room, task.pid, ctx.opts)
              task
            end

          tasks ++ acc
      end

    assert {:error, :overloaded} = Room.create_room(ctx.b, "extra", ctx.opts)

    broadcasters =
      for room <- rooms do
        Task.async(fn ->
          receive do
            :go -> :ok
          end

          for n <- 1..burst do
            payload = {n, System.monotonic_time(:microsecond)}
            assert {:ok, %{delivered: 5}} = Room.broadcast(ctx.b, room, payload, ctx.opts)
          end
        end)
      end

    Enum.each(broadcasters, &send(&1.pid, :go))
    Task.await_many(broadcasters)
    samples = viewers |> Task.await_many() |> List.flatten() |> Enum.sort()
    assert length(samples) == 50 * burst

    [p50, p95, p99] =
      for p <- [50, 95, 99], do: Enum.at(samples, ceil(length(samples) * p / 100) - 1) / 1000

    IO.puts("Room fan-out (ms) p50=#{p50} p95=#{p95} p99=#{p99}")
    assert p99 < 150
  end

  test "viewer revocation removes only that principal and denies immediate rejoin", ctx do
    opts = ctx.opts
    {:ok, _} = Room.create_room(ctx.b, "app", opts)
    {:ok, _} = Room.join(ctx.a, "app", self(), opts)

    other =
      Task.async(fn ->
        receive do
          {:room_event, "app", :broadcast} -> :ok
        end
      end)

    {:ok, _} = Room.join(TestSupport.principal("other", "client"), "app", other.pid, opts)
    {:ok, _} = RouteSync.revoke_principal("t", "uid-a", opts)
    assert {:ok, %{delivered: 1}} = Room.broadcast(ctx.b, "app", :broadcast, opts)
    assert_receive {:room_revoked, "app", :principal}, 500
    assert {:error, :not_found} = Room.join(ctx.a, "app", self(), opts)
    assert :ok = Task.await(other)
    refute_receive {:room_event, _, _}, 10
  end

  for reason <- [:tenant, :route] do
    @tag reason: reason
    test "#{reason} revocation evicts all viewers and stops fan-out", ctx do
      opts = ctx.opts
      {:ok, _} = Room.create_room(ctx.b, "app", Keyword.put(opts, :route_id, "web"))
      {:ok, _} = Room.join(ctx.a, "app", self(), opts)
      reason = ctx.reason

      case reason do
        :tenant -> RouteSync.kill_tenant("t", opts)
        :route -> RouteSync.revoke_route("t", "web", opts)
      end

      assert_receive {:room_revoked, "app", ^reason}, 500
      assert Room.members(ctx.b, "app", opts) == []
      assert {:error, :not_found} = Room.broadcast(ctx.b, "app", :denied, opts)
      refute_receive {:room_event, _, _}, 10
    end
  end

  test "cross-tenant and missing directed grants fail closed", ctx do
    opts = ctx.opts
    {:ok, _} = Room.create_room(ctx.b, "app", opts)

    for viewer <- [%{ctx.a | tenant_id: "other"}, ctx.c] do
      assert {:error, :not_found} = Room.join(viewer, "app", self(), opts)
      assert {:error, :not_found} = Room.broadcast(viewer, "app", "denied", opts)
    end

    assert Room.members(ctx.b, "app", opts) == []
  end

  test "a known route fixes the room owner and policy zone", ctx do
    route = %{
      route_id: Mesh.Ingress.Hostname.mint_route_id(),
      tenant_id: "t",
      shard: "dev",
      owner_actor_uid: "uid-b",
      owner_zone: "restricted"
    }

    assert {:ok, _} = RouteSync.put_route(route, ctx.opts)
    opts = Keyword.merge(ctx.opts, route_id: route.route_id, target_zone: "reviewer")
    assert {:error, :not_found} = Room.create_room(ctx.c, "app", opts)
    assert {:ok, %{zone: "restricted"}} = Room.create_room(ctx.b, "app", opts)
    assert {:error, :not_found} = Room.join(ctx.a, "app", self(), opts)
  end

  test "a rebind of an alias ends the room of its previous owner", ctx do
    alias_of = fn uid ->
      %{route_id: "preview", tenant_id: "t", owner_actor_uid: uid, owner_zone: "reviewer"}
    end

    {:ok, _} = RouteSync.put_named_route(alias_of.("uid-b"), ctx.opts)
    opts = Keyword.put(ctx.opts, :route_id, "preview")
    assert {:ok, _} = Room.create_room(ctx.b, "app", opts)
    assert {:ok, _} = Room.join(ctx.a, "app", self(), opts)

    {:ok, _} = RouteSync.put_named_route(Map.put(alias_of.("uid-b"), :activation_id, "next"), opts)
    refute_receive {:room_revoked, _, _}, 50

    {:ok, _} = RouteSync.rebind_named_route(alias_of.("uid-c"), opts)
    assert_receive {:room_revoked, "app", :rebound}, 500
    assert {:error, :not_found} = Room.join(ctx.a, "app", self(), opts)
    assert {:error, :not_found} = Room.create_room(ctx.b, "app", opts)
    assert {:ok, _} = Room.create_room(ctx.c, "app", opts)
  end

  test "an alias that moved away and back ends the room before the notice arrives", ctx do
    alias_of = fn uid ->
      %{route_id: "preview", tenant_id: "t", owner_actor_uid: uid, owner_zone: "reviewer"}
    end

    {:ok, _} = RouteSync.put_named_route(alias_of.("uid-b"), ctx.opts)
    opts = Keyword.put(ctx.opts, :route_id, "preview")
    {:ok, _} = Room.create_room(ctx.b, "app", opts)
    {:ok, _} = Room.join(ctx.a, "app", self(), opts)
    assert {:ok, %{delivered: 1}} = Room.broadcast(ctx.b, "app", :first, opts)
    assert_receive {:room_event, "app", :first}

    :ok = :sys.suspend(opts[:room])

    for uid <- ["uid-c", "uid-b"] do
      {:ok, _} = RouteSync.rebind_named_route(alias_of.(uid), opts)
      # A broadcast reads the room without the server, which has not seen this.
      assert {:error, :not_found} = Room.broadcast(ctx.b, "app", :leak, opts)
      assert Room.members(ctx.b, "app", opts) == []
    end

    :ok = :sys.resume(opts[:room])
    assert_receive {:room_revoked, "app", :rebound}, 500
    refute_received {:room_event, _, _}
    assert {:error, :not_found} = Room.join(ctx.a, "app", self(), opts)
    assert {:ok, _} = Room.create_room(ctx.b, "app", opts)
  end

  test "viewer slots return on disconnect and explicit leave", ctx do
    opts = ctx.opts
    {:ok, _} = Room.create_room(ctx.b, "app", opts)

    viewers =
      for _ <- 1..5 do
        task =
          Task.async(fn ->
            receive do
              :stop -> :ok
            end
          end)

        {:ok, ref} = Room.join(ctx.a, "app", task.pid, opts)
        assert is_reference(ref)
        task
      end

    assert {:error, :overloaded} = Room.join(ctx.a, "app", self(), opts)
    Enum.each(viewers, &send(&1.pid, :stop))
    Task.await_many(viewers)
    assert_disconnected(ctx, 100)
    assert {:ok, _} = Room.join(ctx.a, "app", self(), opts)
    assert :ok = Room.leave(ctx.a, "app", self(), opts)
    assert [] = Room.members(ctx.b, "app", opts)
  end

  defp assert_disconnected(_, 0), do: flunk("stale viewer slots")

  defp assert_disconnected(ctx, n) do
    if Room.members(ctx.b, "app", ctx.opts) != [] do
      Process.sleep(1)
      assert_disconnected(ctx, n - 1)
    end
  end
end
