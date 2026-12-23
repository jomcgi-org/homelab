defmodule Mesh.DevCoordination do
  @moduledoc "Isolated, in-process coordination quickstart with a local RuntimeService."
  alias Mesh.{Adapter.Stub, Config, MCP, Principal, Runtime}

  def run(opts \\ []) do
    config = Config.default()
    config = put_in(config.http.enabled, false)

    opts =
      Mesh.Supervisor.names(__MODULE__) ++
        [config: config, initial_policy: policy(), idle_ttl_ms: opts[:idle_ttl_ms]]

    with {:ok, supervisor} <- Mesh.Supervisor.start_link(opts) do
      try do
        Stub.put_token(opts[:stub], "dev-a", principal("a", "requester", []))

        Stub.put_token(
          opts[:stub],
          "dev-b",
          principal("b", "responder", [%{kind: "role", key: "reviewer"}])
        )

        scenario(opts)
      after
        Supervisor.stop(supervisor)
      end
    end
  end

  defp scenario(opts) do
    a = fn name, args -> call(opts, "dev-a", name, args) end
    b = fn name, args -> call(opts, "dev-b", name, args) end
    topic = %{"kind" => "role", "key" => "reviewer"}

    with {:ok, _} <- a.("attach", %{}),
         {:ok, _} <- b.("attach", %{}),
         {:ok, %{peers: [%{actor_id: "b", topics: [%{source: "attested"}]}]}} <-
           a.("peers", %{"topic" => topic}),
         {:ok, %{ask_id: id}} <- a.("ask", %{"target" => "b", "payload" => "ready?"}),
         {:ok,
          %{messages: [%{from: "private", payload: "ready?", reply_to: token, msg_id: msg_id}]}} <-
           b.("mesh_inbox", %{}),
         {:error, :not_found} <- b.("notify", %{"target" => "a", "payload" => "denied"}),
         {:ok, %{status: :accepted}} <-
           b.("reply", %{"reply_token" => token, "payload" => "yes"}),
         {:ok, %{acknowledged: 1}} <- b.("ack", %{"msg_ids" => [msg_id]}),
         {:ok, %{messages: [%{msg_id: ^id, payload: "yes"}]}} <- a.("mesh_inbox", %{}),
         {:ok, %{acknowledged: 1}} <- a.("ack", %{"msg_ids" => [id]}),
         {:ok, %{messages: []}} <- a.("mesh_inbox", %{}) do
      {:ok,
       %{
         discovery: "attested",
         hidden_sender_alias: "private",
         ask_reply: "yes",
         reverse_notify: "denied",
         inbox: "acknowledged"
       }}
    else
      _ -> {:error, :scenario_failed}
    end
  end

  defp call(opts, credential, name, args) do
    with {:ok, caller} <- Runtime.verify_caller(credential, opts),
         do: MCP.call(caller, name, args, opts)
  end

  defp principal(id, zone, topics) do
    {:ok, principal} =
      Principal.from_verified(%{
        tenant_id: "demo",
        actor_id: id,
        zone: zone,
        expires_at: System.system_time(:second) + 300,
        attested_topics: topics,
        runtime_binding: %{actor_uid: "uid-" <> id, activation_id: "1", runtime_ref: "local"}
      })

    principal
  end

  defp policy do
    %{
      version: 1,
      tenants: %{
        "demo" => %{
          rules: [
            %{
              from_zone: "requester",
              to_zone: "responder",
              capabilities: [:discover, :ask],
              hidden_sender_alias: "private"
            }
          ]
        }
      }
    }
  end
end
