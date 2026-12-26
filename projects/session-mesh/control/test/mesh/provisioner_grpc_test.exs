defmodule Mesh.ProvisionerGRPCTest do
  use ExUnit.Case, async: true
  alias Mesh.Adapter.ProvisionerGRPC
  alias Mesh.{Provisioner, V1}

  defmodule Server do
    import Plug.Conn
    def init(replies), do: replies

    def call(conn, replies) do
      {:ok, <<0, size::32, payload::binary-size(size)>>, conn} = read_body(conn)
      request = V1.EnsureActorRequest.decode(payload)

      {uid, activation, ref} =
        Agent.get_and_update(replies, fn {reply, calls} ->
          {reply, {reply, [request.actor_id | calls]}}
        end)

      binding = %V1.RuntimeBinding{actor_uid: uid, activation_id: activation, runtime_ref: ref}
      response = V1.EnsureActorResponse.encode(%V1.EnsureActorResponse{runtime_binding: binding})

      conn
      |> put_resp_header("grpc-status", "0")
      |> put_resp_content_type("application/grpc", nil)
      |> send_resp(200, [<<0, byte_size(response)::32>>, response])
    end
  end

  setup do
    replies = start_supervised!({Agent, fn -> {{"", "", ""}, []} end})

    listener =
      start_supervised!(
        {Bandit, plug: {Server, replies}, ip: {127, 0, 0, 1}, port: 0, startup_log: false}
      )

    {:ok, {_, port}} = ThousandIsland.listener_info(listener)
    reply = fn reply -> Agent.update(replies, fn {_, calls} -> {reply, calls} end) end
    %{opts: [endpoint: "127.0.0.1:#{port}"], reply: reply, replies: replies}
  end

  test "a bare UID stays pinned and a qualified name takes the UID of the runtime", ctx do
    ensure = fn id -> ProvisionerGRPC.ensure_actor("t", id, "apps", ctx.opts) end

    ctx.reply.({"uid-1", "run", "space/notes"})
    binding = %{actor_uid: "uid-1", activation_id: "run", runtime_ref: "space/notes"}
    assert {:ok, ^binding} = ensure.("uid-1")
    assert {:ok, ^binding} = ensure.("apps/notes")
    assert {:error, :not_found} = ensure.("uid-2")

    for bad <- ["", "a/b", "apps/notes", "a b", "a\n"] do
      ctx.reply.({bad, "run", "space/notes"})
      assert {:error, :not_found} = ensure.("apps/notes")
    end

    for reply <- [{"uid-1", "", "ref"}, {"uid-1", "run", ""}] do
      ctx.reply.(reply)
      assert {:error, :not_found} = ensure.("apps/notes")
      assert {:error, :not_found} = ensure.("uid-1")
    end
  end

  test "the provisioner caches a UID binding but asks again for a qualified name", ctx do
    server =
      start_supervised!({Provisioner, name: nil, adapter: ProvisionerGRPC, adapter_opts: ctx.opts})

    ctx.reply.({"uid-1", "run", "space/notes"})

    for id <- ["uid-1", "apps/notes"], _ <- 1..2 do
      assert {:ok, %{actor_uid: "uid-1"}} =
               Provisioner.ensure_actor("t", id, "apps", provisioner: server)
    end

    {_, calls} = Agent.get(ctx.replies, & &1)
    assert Enum.frequencies(calls) == %{"uid-1" => 1, "apps/notes" => 2}
    assert Map.keys(:sys.get_state(server).active) == [{"t", "uid-1"}]
  end
end
