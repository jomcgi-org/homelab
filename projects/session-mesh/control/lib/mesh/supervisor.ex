defmodule Mesh.Supervisor do
  @moduledoc "The policy store outlives the reloader. Audit and extensions restart downstream of sessions."
  use Supervisor
  alias Mesh.{Adapter, Audit, AuditSup, Config, Keys, OptInSup, Policy, PolicyStore, SessionSup}

  @doc "Names for a separate local tree. The namespace is a trusted module, never client input."
  def names(namespace) do
    for key <- [
          :name,
          :pg,
          :store,
          :table,
          :keys_server,
          :policy,
          :cluster,
          :sessions,
          :audit_sup,
          :audit_server,
          :opt_in_sup,
          :stub,
          :provisioner,
          :provisioner_stub,
          :acp,
          :room,
          :service_pool,
          :rate_lease,
          :meter_outbox,
          :meter_broker,
          :wakes,
          :wake_tasks,
          :xds_sup,
          :route_sync,
          :route_table,
          :xds,
          :ingress_login,
          :wake_gate,
          :stream_proxy
        ] do
      {key, Module.concat(namespace, key)}
    end
  end

  def start_link(opts \\ []) do
    with {:ok, config} <- Config.validate(opts[:config] || Config.default()) do
      Supervisor.start_link(__MODULE__, Keyword.put(opts, :config, config),
        name: opts[:name] || __MODULE__
      )
    end
  end

  @impl true
  def init(opts) do
    {reply_key, opts} = Keyword.pop(opts, :reply_key)
    config = opts[:config]
    store = opts[:store] || PolicyStore
    table = opts[:table] || :mesh_policy_store
    audit = opts[:audit_server] || Audit
    pg = opts[:pg] || :mesh_pg

    children = [
      {PolicyStore, name: store, table: table},
      %{id: :mesh_pg, start: {:pg, :start_link, [pg]}},
      {Keys, name: opts[:keys_server] || Keys, reply_key: reply_key},
      {Policy, name: opts[:policy] || Policy, store: store, table: table, audit_server: audit},
      {Mesh.Cluster,
       name: opts[:cluster] || Mesh.Cluster, data_region: config.cluster.data_region},
      {SessionSup, opts},
      {AuditSup,
       name: opts[:audit_sup] || AuditSup,
       audit_name: audit,
       fail_closed_actions: config.audit.fail_closed_actions},
      {OptInSup, Keyword.put(opts, :name, opts[:opt_in_sup] || OptInSup)}
    ]

    Supervisor.init(children ++ bootstrap(opts) ++ runtime(opts) ++ wakes(opts) ++ http(opts),
      strategy: :rest_for_one
    )
  end

  # The first audited write must wait for AuditSup. Returning :ignore keeps
  # this child out of the running tree and repeats it on a store restart.
  defp bootstrap(opts) do
    if opts[:initial_policy] do
      [%{id: :initial_policy, start: {__MODULE__, :load_policy, [opts]}}]
    else
      []
    end
  end

  @doc false
  def load_policy(opts) do
    case Policy.reload(opts[:initial_policy], server: opts[:policy] || Policy) do
      {:ok, _} -> :ignore
      {:error, :stale_policy_version} -> :ignore
      error -> error
    end
  end

  defp runtime(opts) do
    if !opts[:runtime] and opts[:config].adapters.runtime.transport == :stub do
      [{Adapter.Stub, name: opts[:stub] || Adapter.Stub}]
    else
      []
    end
  end

  defp wakes(opts) do
    if opts[:config].wedges.coordination.enabled do
      [
        {Task.Supervisor,
         name: opts[:wake_tasks] || Mesh.WakeTasks,
         max_children: opts[:config].limits.wake_bulkhead_max},
        {Mesh.Runtime.Wakes, opts}
      ]
    else
      []
    end
  end

  defp http(opts) do
    http = opts[:config].http

    control =
      if http.enabled do
        [
          {Bandit,
           plug: {Mesh.Router, opts},
           ip: http.ip,
           port: opts[:port] || http.port,
           startup_log: false}
        ]
      else
        []
      end

    if opts[:config].wedges.ingress.enabled && opts[:proxy_port] do
      proxy =
        {Bandit,
         plug: {Mesh.Router, Keyword.put(opts, :proxy_only, true)},
         ip: {127, 0, 0, 1},
         port: opts[:proxy_port],
         startup_log: false}

      control ++ [Supervisor.child_spec(proxy, id: :mesh_stream_proxy)]
    else
      control
    end
  end
end
