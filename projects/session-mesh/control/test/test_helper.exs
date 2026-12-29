# Cap concurrent async modules so timing-sensitive gRPC and lease tests are not
# starved when shared RBE workers report many host schedulers.
ExUnit.start(max_cases: min(System.schedulers_online(), 6))

defmodule Mesh.TestSupport do
  import ExUnit.Callbacks
  alias Mesh.{Adapter.Stub, Config, Principal}

  def mesh(namespace, options \\ []) do
    config = Config.default()
    config = put_in(config.http.enabled, options[:http] || false)
    config = update_in(config.limits, &Map.merge(&1, options[:limits] || %{}))

    opts =
      Mesh.Supervisor.names(namespace) ++
        Keyword.merge([config: config, initial_policy: policy(), port: 0, sink_fun: fn _ -> :ok end], options)

    sup = start_supervised!({Mesh.Supervisor, opts})
    a = principal("a", "client")
    b = principal("b", "reviewer")
    c = principal("c", "reviewer")
    foreign = principal("foreign", "reviewer", "other")
    admin = principal("admin", "admin")

    for caller <- [a, b, c, foreign, admin],
        do: Stub.put_token(opts[:stub], caller.actor_id, caller)

    %{opts: opts, sup: sup, a: a, b: b, c: c, foreign: foreign, admin: admin}
  end

  def principal(id, zone, tenant \\ "t") do
    topics = if zone == "reviewer", do: [%{kind: "role", key: "reviewer"}], else: []

    {:ok, actor} =
      Principal.from_verified(%{
        tenant_id: tenant,
        zone: zone,
        actor_id: id,
        expires_at: System.system_time(:second) + 300,
        attested_topics: topics,
        runtime_binding: %{actor_uid: "uid-" <> id, activation_id: "first", runtime_ref: "local"}
      })

    actor
  end

  def policy do
    %{
      version: 1,
      tenants: %{
        "t" => %{
          admin_zones: ["admin"],
          topic_join_rules: %{"reviewer" => ["repo"]},
          rules: [
            %{
              from_zone: "client",
              to_zone: "reviewer",
              capabilities: [:discover, :notify, :ask, :route],
              hidden_sender_alias: "anonymous-client"
            }
          ]
        }
      }
    }
  end

  def rpc(name, arguments \\ %{}) do
    %{jsonrpc: "2.0", id: 7, method: "tools/call", params: %{name: name, arguments: arguments}}
  end

  def request(opts, token, name, args \\ %{}) do
    conn =
      Plug.Test.conn(:post, "/mcp", Jason.encode!(rpc(name, args)))
      |> Plug.Conn.put_req_header("x-mesh-authorization", "Bearer " <> token)
      |> Mesh.Router.call(opts)

    conn.status
  end
end

# Test files load in parallel, so a module that several of them import comes first.
for file <- ["fuzz", "ingress_corpus", "envoy_fixture", "envoy_wire", "envoy_module_fake", "store_gate"],
    do: Code.require_file("support/#{file}.exs", __DIR__)
