defmodule Mesh.ServicePoolTest do
  use ExUnit.Case, async: true
  alias Mesh.{Policy, ServicePool, Session, SessionSup, TestSupport, Topic}

  setup do
    %{opts: opts, a: caller} = ctx = TestSupport.mesh(__MODULE__)

    start_supervised!(
      {ServicePool, name: opts[:service_pool], pg: opts[:pg], max_inflight_per_worker: 2}
    )

    {:ok, _} = SessionSup.attach(caller, opts)
    ctx
  end

  defp attach_worker(principal, opts) do
    topic = %Topic{kind: "service", key: "review", source: :attested}
    {:ok, pid} = SessionSup.attach(%{principal | attested_topics: [topic]}, opts)
    pid
  end

  defp call(ctx, payload), do: ServicePool.call_service(ctx.a, "review", payload, ctx.opts)

  test "least load wins, ties rotate, full workers reject and release restores capacity", ctx do
    b = attach_worker(ctx.b, ctx.opts)
    c = attach_worker(ctx.c, ctx.opts)
    assert {:ok, %{worker_actor_id: "b", ask_id: id}} = call(ctx, "first")
    assert is_binary(id)
    assert {:ok, %{worker_actor_id: "c", ask_id: second}} = call(ctx, "second")
    assert {:ok, %{worker_actor_id: "b"}} = call(ctx, "third")
    assert {:ok, %{worker_actor_id: "c"}} = call(ctx, "fourth")
    assert {:error, :overloaded} = call(ctx, "full")
    assert :ok = ServicePool.release({"t", second}, ctx.opts)
    assert {:ok, %{worker_actor_id: "c"}} = call(ctx, "last")

    assert {:ok, [%{payload: "first", reply_to: token}, %{payload: "third"}]} =
             Session.mesh_inbox(b)

    assert is_binary(token)

    assert {:ok, [%{payload: "second"}, %{payload: "fourth"}, %{payload: "last"}]} =
             Session.mesh_inbox(c)
  end

  test "an accepted reply releases its own reservation exactly once", ctx do
    worker = attach_worker(ctx.b, ctx.opts)
    assert {:ok, %{ask_id: first}} = call(ctx, "first")
    assert {:ok, %{ask_id: second}} = call(ctx, "second")
    assert {:error, :overloaded} = call(ctx, "full")
    assert {:ok, [_, %{reply_to: token}]} = Session.mesh_inbox(worker)
    assert {:ok, :accepted} = Session.reply(ctx.b, token, "done", ctx.opts)
    assert {:ok, _} = call(ctx, "third")
    assert {:ok, :replayed} = Session.reply(ctx.b, token, "done", ctx.opts)
    assert :ok = ServicePool.release({"t", second}, ctx.opts)
    assert :ok = ServicePool.release({"other", first}, ctx.opts)
    assert {:error, :overloaded} = call(ctx, "still full")
    assert :ok = ServicePool.release({"t", first}, ctx.opts)
    assert {:ok, _} = call(ctx, "fourth")
  end

  test "claimed service topics and parked workers are ineligible", ctx do
    policy =
      TestSupport.policy()
      |> Map.put(:version, 2)
      |> put_in([:tenants, "t", :topic_join_rules, "reviewer"], ["service"])

    assert {:ok, _} = Policy.reload(policy, ctx.opts)
    {:ok, claimed} = SessionSup.attach(ctx.b, ctx.opts)
    topic = %Topic{kind: "service", key: "review", source: :claimed}
    assert {:ok, _} = Session.set_topics(claimed, [topic])
    assert claimed in :pg.get_members(ctx.opts[:pg], {:topic, "t", "service", "review"})
    assert {:error, :not_found} = call(ctx, "claimed")
    attested = attach_worker(ctx.c, ctx.opts)
    assert {:ok, %{worker_actor_id: "c"}} = call(ctx, "valid")
    assert :ok = Session.park(attested)
    assert {:error, :not_found} = call(ctx, "parked")
    assert {:ok, []} = Session.mesh_inbox(claimed)
    assert {:ok, [%{payload: "valid"}]} = Session.mesh_inbox(attested)
  end

  test "the tenant and both directed capabilities are mandatory", ctx do
    foreign = attach_worker(ctx.foreign, ctx.opts)
    assert {:error, :not_found} = call(ctx, "foreign")
    b = attach_worker(ctx.b, ctx.opts)

    for {grant, version} <- [discover: 2, ask: 3] do
      policy =
        TestSupport.policy()
        |> Map.put(:version, version)
        |> put_in([:tenants, "t", :rules, Access.at(0), :capabilities], [grant])

      assert {:ok, _} = Policy.reload(policy, ctx.opts)
      assert {:error, :not_found} = call(ctx, "forbidden")
    end

    assert {:ok, []} = Session.mesh_inbox(b)
    assert {:ok, []} = Session.mesh_inbox(foreign)
  end

  test "failed delivery returns the slot and concurrent asks cannot overbook", ctx do
    worker = attach_worker(ctx.b, ctx.opts)
    assert {:error, :overloaded} = call(ctx, String.duplicate("x", 65_537))
    results = for _ <- 1..10, do: Task.async(fn -> call(ctx, "race") end)
    replies = Task.await_many(results)
    assert Enum.count(replies, &match?({:ok, _}, &1)) == 2
    assert Enum.count(replies, &(&1 == {:error, :overloaded})) == 8
    assert {:ok, [_, _]} = Session.mesh_inbox(worker)
  end
end
