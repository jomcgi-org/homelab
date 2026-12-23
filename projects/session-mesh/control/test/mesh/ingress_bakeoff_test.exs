# Also load the shared Envoy harness when running this file by itself.
Code.require_file("envoy_integration_test.exs", __DIR__)

defmodule Mesh.IngressBakeoffTest do
  use ExUnit.Case
  import Mesh.EnvoyFixture
  alias Mesh.{RouteSync, StreamProxy}

  if !Mesh.EnvoyFixture.binary(), do: @moduletag(skip: "requires Envoy 1.40.2")

  @tag :tmp_dir
  @tag timeout: 30_000
  test "three RouteSync replicas converge without resetting established Envoy streams", %{
    tmp_dir: dir
  } do
    static = measure(__MODULE__.Static, :ext_authz, dir)
    dynamic = measure(__MODULE__.Dynamic, :rds, dir)

    for {size, baseline} <- static do
      rds = Map.fetch!(dynamic, size)
      delta = Map.new(rds.warm_us, fn {p, latency} -> {p, latency - baseline.warm_us[p]} end)

      IO.puts(
        Jason.encode!(%{
          routes: size,
          replicas: 3,
          ext_authz: baseline,
          rds: rds,
          warm_delta_us: delta
        })
      )
    end
  end

  defp measure(namespace, mode, dir) do
    ctx = setup_mesh(namespace, mode, dir)
    writer = replica(namespace, Writer, ctx)
    follower = replica(namespace, Follower, ctx)
    nodes = [ctx.opts, writer, follower]
    eventually(fn -> Enum.all?(nodes, &(map_size(RouteSync.version_vector(&1).owners) == 3)) end)
    streams = for _ <- 1..3, do: events(ctx)

    measurements =
      for {first, size} <- [{2, 100}, {101, 1_000}, {1_001, 3_000}], into: %{} do
        for n <- first..size, do: publish(ctx, writer, n, 1)
        eventually(fn -> Enum.all?(nodes, &(length(RouteSync.list_routes(&1)) == size)) end)
        # Churn unrelated routes at 20 updates/s. The last write is our
        # barrier, so coalesced RDS snapshots need only ACK the final vector.
        for n <- 2..5 do
          publish(ctx, writer, n, div(size, 100) + 1)
          Process.sleep(50)
        end

        {route, start} = barrier(ctx, writer, follower, div(size, 100) + 1)
        # Static Envoy has no discovery ACK. Its first successful probe
        # measures visibility. For RDS measure the actual version echo too.
        ack_us =
          if mode == :rds do
            ack(ctx.opts)
            System.monotonic_time(:microsecond) - start
          end

        assert request(ctx, auth(), "/", route.hostname).status == 200
        visible_us = System.monotonic_time(:microsecond) - start

        samples =
          for _ <- 1..100 do
            {us, %{status: 200}} = :timer.tc(fn -> request(ctx) end)
            us
          end

        for ref <- streams do
          refute_received {^ref, {:error, _}}
          refute_received {^ref, :done}
          assert_receive {^ref, {:data, "data: alive" <> _}}, 1_000
        end

        assert StreamProxy.active_stream_count(ctx.opts[:stream_proxy]) == length(streams)

        {size,
         %{
           publish_to_ack_us: ack_us,
           publish_to_probe_us: visible_us,
           warm_us: percentiles(samples),
           stream_resets: 0
         }}
      end

    :ok = StreamProxy.expire_lease(ctx.opts[:stream_proxy])
    for ref <- streams, do: assert_receive({^ref, {:error, _}}, 2_000)
    measurements
  end

  # Limit the subscription to this update so bulk setup does not fill
  # the measurement process mailbox. Both replicas must see the write.
  defp barrier(ctx, writer, follower, epoch) do
    Task.async(fn ->
      for node <- [ctx.opts, follower], do: :ok = RouteSync.subscribe(self(), node)
      start = System.monotonic_time(:microsecond)
      %{owner_incarnation: owner, seq: seq} = route = publish(ctx, writer, 6, epoch)
      for _ <- 1..2, do: assert_receive({:mesh_route_update, %{owners: %{^owner => ^seq}}}, 2_000)

      for node <- [ctx.opts, follower],
          do: assert({:ok, ^route} = RouteSync.lookup_route(route.route_id, node))

      {route, start}
    end)
    |> Task.await()
  end

  defp replica(ns, suffix, ctx) do
    opts = Mesh.Supervisor.names(Module.concat(ns, suffix))

    start_supervised!(
      {RouteSync, name: opts[:route_sync], route_table: opts[:route_table], pg: ctx.opts[:pg]},
      id: opts[:route_sync]
    )

    opts
  end

  defp publish(ctx, writer, n, epoch) do
    id = Base.encode16(<<n::128>>, case: :lower)
    route = ctx.route |> Map.drop([:hostname]) |> Map.merge(%{route_id: id, route_epoch: epoch})
    {:ok, route} = RouteSync.put_route(route, writer)
    route
  end

  defp percentiles(samples) do
    sorted = Enum.sort(samples)
    %{p50: Enum.at(sorted, 49), p95: Enum.at(sorted, 94), p99: Enum.at(sorted, 98)}
  end
end
