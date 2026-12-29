defmodule Mesh.OptInSup do
  @moduledoc "Each enabled extension gets its own supervisor. Disabled features have no children."
  use Supervisor
  alias Mesh.Adapter.{ProvisionerGRPC, ProvisionerStub}
  alias Mesh.Meter.{Broker, Outbox}
  alias Mesh.{Provisioner, RateLease, RouteSync, ServicePool}

  def start_link(opts \\ [])
  def start_link(%Mesh.Config{} = config), do: start_link(config: config)

  def start_link(opts) do
    Supervisor.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  @impl true
  def init(opts) do
    config = Keyword.get(opts, :config, Mesh.Config.default())
    opts = Keyword.put(opts, :config, config)
    endpoint = config.adapters.provisioner.endpoint
    configured = not is_nil(endpoint) or not is_nil(opts[:provisioner_adapter])
    provisioners = if configured or config.extensions.acp.enabled, do: [provisioner(opts)], else: []

    extensions =
      for {feature, %{enabled: true}} <- config.extensions do
        feature(feature, workers(feature, opts))
      end

    loaders =
      if config.wedges.coordination.enabled and config.adapters.mailbox_store.backend in [:disk, :postgres],
        do: [isolated(Mesh.ParkedLoader, Keyword.take(opts, [:pg, :sessions, :cluster, :mailbox_store, :wakes]))],
        else: []

    Supervisor.init(routes(opts) ++ provisioners ++ extensions ++ loaders,
      strategy: :one_for_one,
      max_restarts: 1_000,
      max_seconds: 1
    )
  end

  defp workers(feature, opts) when feature in [:acp, :room],
    do: [Mesh.Frontend.worker(feature, opts)]

  defp workers(:service_pool, opts) do
    pool = Keyword.take(opts, [:pg, :config, :table, :keys_server, :max_inflight_per_worker])
    [{ServicePool, Keyword.put(pool, :name, opts[:service_pool] || ServicePool)}]
  end

  defp workers(:rate_lease, opts) do
    lease = opts[:config].extensions.rate_lease

    options =
      [
        name: opts[:rate_lease] || RateLease,
        pg: opts[:pg] || :mesh_pg,
        refresh_ms: lease.refresh_ms,
        ttl_ms: lease.ttl_ms,
        metrics_table: opts[:metrics_table],
        initial_quotas: [req_per_sec: lease.req_per_sec, wake_per_sec: lease.wake_per_sec]
      ] ++ Keyword.take(opts, [:expected_cluster_size])

    [{RateLease, options}]
  end

  defp workers(:meter, opts) do
    config = opts[:config]
    outbox = opts[:meter_outbox] || Outbox
    broker = opts[:meter_broker] || Broker
    holder = holder_id(opts[:holder_id] || System.get_env("MESH_HOLDER_ID"), broker)

    # Pick the temporary journal once, so worker restarts reopen the same file.
    dir =
      opts[:meter_data_dir] ||
        Path.join(System.tmp_dir!(), "mesh-meter-#{System.pid()}-#{outbox}")

    [
      {Outbox, name: outbox, data_dir: dir},
      {Broker,
       name: broker,
       holder_id: holder,
       bucket_pct: config.extensions.meter.bucket_pct,
       outbox: outbox,
       keys_server: opts[:keys_server] || Mesh.Keys,
       metrics_table: opts[:metrics_table],
       adapter: Mesh.Meter.GRPC,
       adapter_opts: [
         endpoint: config.adapters.meter.endpoint,
         allow_insecure_local: config.wedges.ingress.local_dev_only
       ],
       outage_fallback_units: config.extensions.meter.outage_fallback_units}
    ]
  end

  defp holder_id(id, broker) when id in [nil, ""] do
    holder_id("#{:net_adm.localhost()}-#{node()}-#{broker}", broker)
  end

  defp holder_id(id, _) do
    if Regex.match?(~r/\A[A-Za-z0-9_.-]{1,128}\z/, id),
      do: id,
      else: Base.url_encode64(:crypto.hash(:sha256, id), padding: false)
  end

  defp provisioner(opts) do
    config = opts[:config]
    settings = config.adapters.provisioner
    stub = opts[:provisioner_stub] || ProvisionerStub

    {adapter, adapter_opts} =
      case opts[:provisioner_adapter] do
        {module, options} ->
          {module, options}

        nil when settings.transport == :grpc and not is_nil(settings.endpoint) ->
          {ProvisionerGRPC,
           [
             endpoint: settings.endpoint,
             allow_insecure_local: config.wedges.ingress.local_dev_only
           ]}

        module ->
          {module || ProvisionerStub, opts[:provisioner_adapter_opts] || []}
      end

    {children, adapter_opts} =
      if adapter == ProvisionerStub and is_nil(adapter_opts[:server]) do
        {[{ProvisionerStub, name: stub}], Keyword.put(adapter_opts, :server, stub)}
      else
        {[], adapter_opts}
      end

    worker =
      {Provisioner,
       name: opts[:provisioner] || Provisioner,
       adapter: adapter,
       adapter_opts: adapter_opts,
       cold_wake_timeout_ms: config.limits.cold_wake_timeout_ms,
       wake_bulkhead_max: config.limits.wake_bulkhead_max}

    feature(:provisioner, children ++ [worker])
  end

  defp routes(opts) do
    config = opts[:config]
    ingress = config.wedges.ingress
    extensions = config.extensions

    if ingress.enabled or extensions.acp.enabled or extensions.room.enabled or
         config.adapters.route_store.backend != :runtime_derived do
      sync =
        Keyword.merge(opts,
          name: opts[:route_sync] || RouteSync,
          route_table: opts[:route_table] || :mesh_route_sync,
          lease_ttl_ms: opts[:lease_ttl_ms] || ingress.lease_ttl_ms,
          sandbox_domain: opts[:sandbox_domain] || ingress.sandbox_domain
        )

      [{RouteSync, sync} | ingress_workers(ingress, opts)]
    else
      []
    end
  end

  defp ingress_workers(%{enabled: false}, _opts), do: []

  defp ingress_workers(ingress, opts) do
    module = if Mesh.Ingress.EnvoyControl.enabled?(opts), do: ingress.envoy_module
    envoy_control = if module, do: opts[:envoy_control] || Mesh.Ingress.EnvoyControl

    clients =
      if ingress.oidc_token_url,
        do: [{Finch, oidc_finch(opts)}],
        else: []

    caller_cache =
      if Map.get(ingress, :caller_cache_ttl_ms, 0) > 0,
        do: [isolated(Mesh.Ingress.CallerCache, name: opts[:caller_cache] || Mesh.Ingress.CallerCache)],
        else: []

    clients ++ caller_cache ++ [
      isolated(Mesh.Ingress.Login,
        name: opts[:ingress_login] || Mesh.Ingress.Login,
        auth_host: ingress.auth_host,
        pg: opts[:pg] || :mesh_pg,
        mesh_issuer: ingress.mesh_issuer,
        keys_server: opts[:keys_server] || Mesh.Keys
      ),
      isolated(
        Mesh.Ingress.WakeGate,
        Keyword.put(opts, :name, opts[:wake_gate] || Mesh.Ingress.WakeGate)
      ),
      isolated(Mesh.UpstreamPool, name: opts[:upstream_pool] || Mesh.UpstreamPool),
      isolated(
        Mesh.StreamProxy,
        Keyword.merge(opts,
          name: opts[:stream_proxy] || Mesh.StreamProxy,
          envoy_control: envoy_control,
          lease_ttl_ms: ingress.lease_ttl_ms,
          auto_renew: true
        )
      )
    ] ++ envoy_module(module, envoy_control, ingress, opts) ++ launchers(ingress, opts)
  end

  defp envoy_module(nil, _, _, _), do: []

  defp envoy_module(module, name, ingress, opts) do
    [
      isolated(
        Mesh.Ingress.EnvoyControl,
        Keyword.merge(opts,
          name: name,
          control_socket: module.control_socket,
          lease_ttl_ms: ingress.lease_ttl_ms,
          auto_renew: true
        )
      )
    ]
  end

  defp launchers(%{launch_zones: []}, _opts), do: []

  defp launchers(ingress, opts) do
    [
      isolated(
        Mesh.Ingress.Launcher,
        [
          name: opts[:ingress_launcher] || Mesh.Ingress.Launcher,
          config: opts[:config],
          auth_host: ingress.auth_host,
          mesh_issuer: ingress.mesh_issuer,
          pg: opts[:pg] || :mesh_pg
        ] ++ Keyword.take(opts, [:max_launches_per_principal, :max_launch_entries])
      )
    ]
  end

  # A private CA replaces the public roots, so an in-cluster provider needs no
  # internet egress. An unreadable file fails each request closed.
  defp oidc_finch(opts) do
    name = [name: opts[:oidc_finch] || Mesh.Ingress.Login.Finch]

    case opts[:oidc_ca_file] || System.get_env("MESH_OIDC_CA_FILE") do
      empty when empty in [nil, ""] ->
        name

      ca_file ->
        tls = [verify: :verify_peer, cacertfile: ca_file]
        name ++ [pools: %{default: [conn_opts: [transport_opts: tls]]}]
    end
  end

  defp isolated(module, opts), do: feature(module, [{module, opts}])

  defp feature(id, children) do
    strategy = if id == :meter, do: :rest_for_one, else: :one_for_one
    %{id: id, type: :supervisor, start: {__MODULE__, :start_feature, [children, strategy]}}
  end

  # Bound feature supervisor restarts below the parent intensity limit, even
  # when a worker repeatedly exits as soon as it starts.
  @doc false
  def start_feature(children, strategy) do
    Process.sleep(25)
    Supervisor.start_link(children, strategy: strategy)
  end
end
