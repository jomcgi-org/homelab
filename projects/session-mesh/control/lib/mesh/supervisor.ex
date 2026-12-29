defmodule Mesh.Supervisor do
  @moduledoc "The policy store outlives the reloader. Audit and extensions restart downstream of sessions."
  use Supervisor
  alias Mesh.{Adapter, Audit, AuditSup, Config, Keys, OptInSup, Policy, PolicyStore, SessionSup}
  alias Mesh.Store.{Mailbox, Route}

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
          :metrics,
          :metrics_table,
          :mailbox_store,
          :route_store,
          :stub,
          :runtime_pool,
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
          :route_sync,
          :route_table,
          :ingress_login,
          :ingress_launcher,
          :oidc_finch,
          :wake_gate,
          :stream_proxy,
          :envoy_control,
          :upstream_pool,
          :caller_cache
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
  def init({:extensions, opts, store}) do
    # Open the journal before RouteSync restores routes and accepts subscribers.
    {:ok, {flags, children}} = OptInSup.init(opts)
    {:ok, {flags, [Route.child_spec(store) | children]}}
  end

  def init(opts) do
    {keys, opts} =
      Keyword.split(opts, [
        :reply_key,
        :reply_keys,
        :mesh_jwt_key,
        :mesh_jwt_keys,
        :charge_token_key,
        :charge_token_keys
      ])
    {audit_opts, opts} = Keyword.split(opts, [:spool_dir, :sink_fun])
    config = opts[:config]
    mailbox = config.adapters.mailbox_store
    routes = config.adapters.route_store
    # Keep store credentials out of request handlers and session snapshots.
    config = put_in(config.adapters.mailbox_store.dsn, nil)
    config = put_in(config.adapters.route_store.dsn, nil)
    opts = Keyword.put(opts, :config, config)
    store = opts[:store] || PolicyStore
    table = opts[:table] || :mesh_policy_store
    audit = opts[:audit_server] || Audit
    pg = opts[:pg] || :mesh_pg

    children = [
      {PolicyStore, name: store, table: table},
      {Mesh.Cluster,
       name: opts[:cluster] || Mesh.Cluster,
       data_region: config.cluster.data_region,
       allow_insecure_dist: opts[:allow_insecure_dist]},
      %{id: :mesh_pg, start: {:pg, :start_link, [pg]}},
      {Keys,
       Keyword.merge(keys,
         name: opts[:keys_server] || Keys,
         require_shared_reply_key: Node.alive?() or mailbox.backend != :memory
       )},
      {Policy,
       name: opts[:policy] || Policy,
       store: store,
       table: table,
       audit_server: audit,
       metrics_table: opts[:metrics_table]},
      {SessionSup, opts},
      {AuditSup,
       Keyword.merge(audit_opts,
         name: opts[:audit_sup] || AuditSup,
         audit_name: audit,
         fail_closed_actions: config.audit.fail_closed_actions,
         metrics_table: opts[:metrics_table]
       )},
      extensions(opts, routes),
      {Mesh.Metrics,
       name: opts[:metrics] || Mesh.Metrics, table: opts[:metrics_table] || :mesh_metrics},
      {Mailbox, [name: opts[:mailbox_store] || Mailbox] ++ store_options(mailbox)}
    ]

    children =
      if routes.backend == :runtime_derived,
        do: children ++ [{Route, name: opts[:route_store] || Route}],
        else: children

    # The pool comes last, so its restart cuts no live stream.
    Supervisor.init(
      children ++ bootstrap(opts) ++ runtime(opts) ++ wakes(opts) ++ http(opts) ++ pool(opts),
      strategy: :rest_for_one
    )
  end

  defp store_options(settings) do
    {dsn, settings} = Map.pop(settings, :dsn)
    options = Map.to_list(settings)
    if dsn, do: Keyword.put(options, :dsn_fn, fn -> dsn end), else: options
  end

  defp extensions(opts, %{backend: :runtime_derived}),
    do: {OptInSup, Keyword.put(opts, :name, opts[:opt_in_sup] || OptInSup)}

  defp extensions(opts, routes) do
    name = opts[:opt_in_sup] || OptInSup
    opts = Keyword.put_new(opts, :route_store, Route)
    store = [name: opts[:route_store]] ++ store_options(routes)

    %{
      id: OptInSup,
      type: :supervisor,
      start: {Supervisor, :start_link, [__MODULE__, {:extensions, opts, store}, [name: name]]}
    }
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

  defp pool(opts) do
    runtime = opts[:config].adapters.runtime

    if !opts[:runtime] and runtime.transport == :grpc and is_binary(runtime.endpoint) do
      {Adapter.GRPC, rpc} = Mesh.Runtime.adapter(opts)
      [{Adapter.GRPC.Pool, Keyword.put(rpc, :name, rpc[:pool])}]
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

    ingress = opts[:config].wedges.ingress
    # Envoy does not use this listener when its own module carries the streams.
    port = if ingress.envoy_module.enabled, do: nil, else: ingress.proxy_port
    port = Keyword.get(opts, :proxy_port, port)

    if http.enabled and ingress.enabled and not is_nil(port) do
      proxy =
        {Bandit,
         plug: {Mesh.Router, Keyword.put(opts, :proxy_only, true)},
         ip: {127, 0, 0, 1},
         port: port,
         # Bandit counts only received bytes as activity. An HTTP/2 connection
         # that carries server streams alone receives none, and the default of
         # 60 seconds would reset all of them. Envoy is the only client of this
         # loopback listener, and it closes the connections that it leaves idle.
         thousand_island_options: [read_timeout: :infinity],
         startup_log: false}

      control ++ [Supervisor.child_spec(proxy, id: :mesh_stream_proxy)]
    else
      control
    end
  end
end
