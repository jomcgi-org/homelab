defmodule Mesh.XDS do
  @moduledoc "Envoy v3 REST route discovery. Both modes authorize at the mesh control listener."
  use GenServer
  alias Mesh.RouteSync

  @type_url "type.googleapis.com/envoy.config.route.v3.RouteConfiguration"
  @resource_url "type.googleapis.com/envoy.service.discovery.v3.Resource"
  @disabled %{
    "envoy.filters.http.ext_authz" => %{
      "@type" =>
        "type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthzPerRoute",
      "disabled" => true
    }
  }

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  @impl true
  def init(opts) do
    opts = Keyword.put_new(opts, :route_sync, RouteSync)
    :ok = RouteSync.subscribe(self(), opts)
    {:ok, %{opts: opts, cache: nil}}
  end

  @impl true
  def handle_info({event, _}, state) when event in [:mesh_route_update, :mesh_tombstone],
    do: {:noreply, %{state | cache: nil}}

  @impl true
  def handle_call(:rds_enabled, _, state), do: {:reply, rds_enabled?(state.opts), state}

  # Check the source vector on every request. A subscriber notification can
  # still be in the mailbox when Envoy polls just after a revoke.
  def handle_call({:config, overrides, client_version}, _, state) do
    opts = Keyword.merge(state.opts, overrides)
    version = current_version(opts)
    key =
      {version, port(opts), opts[:proxy_cluster], opts[:control_cluster], opts[:ttl_ms],
       auth_host(opts)}

    case state.cache do
      _ when version == client_version ->
        {:reply, :not_modified, state}

      {^key, config} ->
        {:reply, config, state}

      _ ->
        config = config(opts, version)
        {:reply, config, %{state | cache: {key, config}}}
    end
  end

  @spec build_route_config(keyword()) :: %{
          version_info: String.t(),
          route_config: map(),
          ttl: String.t()
        }
  def build_route_config(opts \\ []) do
    fetch_config(opts, nil)
  end

  # A 304 should not copy the entire route configuration into the HTTP process.
  defp fetch_config(opts, client_version) do
    if server = opts[:xds] || (opts == [] && Process.whereis(__MODULE__)) do
      GenServer.call(server, {:config, opts, client_version})
    else
      version = current_version(opts)
      if version == client_version, do: :not_modified, else: config(opts, version)
    end
  end

  defp current_version(opts), do: RouteSync.version_vector(opts) |> RouteSync.encode_version()

  defp config(opts, version) do
    hosts = Enum.map(RouteSync.list_routes(opts), &virtual_host(&1, opts))

    hosts =
      if host = auth_host(opts) do
        callback = %{
          match: %{path: "/.mesh/oauth/callback"},
          route: %{cluster: opts[:control_cluster] || "mesh_control"},
          typed_per_filter_config: @disabled
        }

        [%{name: "auth", domains: [host], routes: [callback]} | hosts]
      else
        hosts
      end

    fallback = %{
      name: "unmapped",
      domains: ["*"],
      routes: [%{match: %{prefix: "/"}, direct_response: %{status: 404}}]
    }

    %{
      version_info: version,
      route_config: %{name: "mesh_routes", virtual_hosts: hosts ++ [fallback]},
      ttl: duration(opts[:ttl_ms] || 20_000)
    }
  end

  defp auth_host(opts),
    do: opts[:auth_host] || (opts[:config] && opts[:config].wedges.ingress.auth_host)

  defp port(opts),
    do:
      opts[:envoy_port] || opts[:listener_port] || opts[:public_port] || opts[:listen_port] ||
        opts[:port]

  defp virtual_host(route, opts) do
    host = route.hostname
    domains = if port(opts) in 1..65_535, do: [host, "#{host}:#{port(opts)}"], else: [host]

    %{
      name: route.route_id,
      domains: domains,
      response_headers_to_add: [
        %{
          header: %{key: "X-Robots-Tag", value: "noindex"},
          append_action: "OVERWRITE_IF_EXISTS_OR_ADD"
        }
      ],
      routes: [
        %{
          match: %{prefix: "/.mesh/ext_authz"},
          direct_response: %{status: 404},
          typed_per_filter_config: @disabled
        },
        # Services mint charge tokens on the control port, never through here.
        %{
          match: %{prefix: "/.mesh/meter"},
          direct_response: %{status: 404},
          typed_per_filter_config: @disabled
        },
        %{
          match: %{prefix: "/.mesh/"},
          route: %{cluster: opts[:control_cluster] || "mesh_control"},
          typed_per_filter_config: @disabled
        },
        %{
          match: %{prefix: "/"},
          route: %{
            cluster: opts[:proxy_cluster] || "mesh_stream_proxy",
            timeout: "0s",
            upgrade_configs: [%{upgrade_type: "websocket"}]
          }
        }
      ]
    }
  end

  def rds_enabled?(opts) do
    case opts[:config] do
      nil -> opts[:experimental_rds] == true and opts[:local_dev_only] == true
      config ->
        ingress = config.wedges.ingress
        ingress.mode == :rds and ingress.experimental_rds and ingress.local_dev_only
    end
  end

  @spec handle_rds_request(map(), keyword()) :: {:ok, map()} | :not_modified | {:error, :disabled}
  def handle_rds_request(request, opts \\ []) do
    if rds_enabled?(opts), do: discover(request, opts), else: {:error, :disabled}
  end

  defp discover(request, opts) do
    version = request["version_info"] || request["versionInfo"] || request[:version_info]

    names =
      request["resource_names"] || request["resourceNames"] || request[:resource_names] || []

    case fetch_config(opts, unless(opts[:force], do: version)) do
      :not_modified ->
        :not_modified

      config ->
        requested = is_list(names) and (names == [] or "mesh_routes" in names)
        {:ok, response(config, if(requested, do: [resource(config)], else: []))}
    end
  end

  @doc "Wrap the RDS resource for an explicit xDS TTL probe on the target Envoy build."
  def build_ttl_discovery_response(opts \\ []) do
    config = build_route_config(opts)

    response(config, [
      %{
        "@type" => @resource_url,
        "name" => config.route_config.name,
        "version" => config.version_info,
        "ttl" => config.ttl,
        "resource" => resource(config)
      }
    ])
  end

  defp resource(config), do: Map.put(config.route_config, "@type", @type_url)

  defp response(config, resources) do
    %{"version_info" => config.version_info, "type_url" => @type_url, "resources" => resources}
  end

  defp duration(ms) when rem(ms, 1_000) == 0, do: "#{div(ms, 1_000)}s"

  defp duration(ms),
    do: "#{div(ms, 1_000)}.#{String.pad_leading(to_string(rem(ms, 1_000)), 3, "0")}s"

  @doc """
  Render the Envoy bootstrap. The listener binds loopback and trusts no
  forwarding header by default. A pod sidecar sets `:bind_address` and counts
  the proxies in front of it in `:xff_num_trusted_hops`. The admin listener and
  both upstream clusters always stay on loopback.
  """
  @spec envoy_bootstrap_yaml(:ext_authz | :rds, keyword()) :: String.t()
  def envoy_bootstrap_yaml(mode, opts \\ []) do
    if mode == :rds and not bootstrap_rds?(opts) do
      raise ArgumentError, "RDS requires experimental_rds and local_dev_only"
    end

    control = opts[:control_cluster] || "mesh_control"
    proxy = opts[:proxy_cluster] || "mesh_stream_proxy"
    control_port = opts[:control_port] || 4000
    bind_address = opts[:bind_address] || "127.0.0.1"
    xff_hops = opts[:xff_num_trusted_hops] || 0

    unless is_integer(xff_hops) and xff_hops >= 0 do
      raise ArgumentError, "xff_num_trusted_hops must be a non-negative integer"
    end

    routes =
      routing(mode, opts, control, proxy)
      |> String.trim_trailing()
      |> String.replace("\n", "\n              ")

    """
    node: {id: mesh-gateway, cluster: mesh}
    admin:
      address:
        socket_address: {address: 127.0.0.1, port_value: #{opts[:admin_port] || 9901}}
    static_resources:
      listeners:
        - name: mesh_ingress
          address:
            socket_address: {address: "#{bind_address}", port_value: #{port(opts) || 8080}}
          filter_chains:
            - filters:
              - name: envoy.filters.network.http_connection_manager
                typed_config:
                  "@type": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
                  stat_prefix: mesh
                  codec_type: AUTO
                  use_remote_address: true
                  xff_num_trusted_hops: #{xff_hops}
                  normalize_path: true
                  merge_slashes: true
                  path_with_escaped_slashes_action: REJECT_REQUEST
                  upgrade_configs: [{upgrade_type: websocket}]
                  #{routes}
                  http_filters:
                    - name: envoy.filters.http.ext_authz
                      typed_config:
                        "@type": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthz
                        failure_mode_allow: false
                        status_on_error: {code: ServiceUnavailable}
                        http_service:
                          server_uri:
                            uri: http://127.0.0.1:#{control_port}
                            cluster: #{control}
                            timeout: 20s
                          path_prefix: "/.mesh/ext_authz"
                          authorization_request:
                            allowed_headers:
                              patterns:
                                - exact: x-mesh-authorization
                                - exact: x-envoy-external-address
                                - exact: cookie
                                - exact: origin
                                - exact: upgrade
                                - exact: sec-fetch-site
                                - exact: sec-fetch-mode
                                - exact: accept
                                - exact: content-type
                          authorization_response:
                            allowed_upstream_headers:
                              patterns:
                                - prefix: x-mesh-
                                - exact: cookie
                                - exact: traceparent
                            allowed_upstream_headers_to_append:
                              patterns: [{exact: tracestate}]
                            allowed_client_headers_on_success:
                              patterns:
                                - exact: content-security-policy
                                - exact: x-robots-tag
                                - exact: set-cookie
                    - name: envoy.filters.http.router
                      typed_config:
                        "@type": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router
      clusters:
    #{cluster(control, control_port)}#{cluster(proxy, opts[:proxy_port] || 4001)}
          typed_extension_protocol_options:
            envoy.extensions.upstreams.http.v3.HttpProtocolOptions:
              "@type": type.googleapis.com/envoy.extensions.upstreams.http.v3.HttpProtocolOptions
              use_downstream_protocol_config:
                http_protocol_options: {}
                http2_protocol_options: {}
    """
  end

  # The local benchmark requests a bootstrap from its running default tree.
  defp bootstrap_rds?([]) do
    is_pid(Process.whereis(__MODULE__)) and GenServer.call(__MODULE__, :rds_enabled)
  end

  defp bootstrap_rds?(opts), do: rds_enabled?(opts)

  defp routing(:ext_authz, _opts, control, proxy) do
    """
    route_config:
      name: mesh_routes
      virtual_hosts:
        - name: sandbox
          domains: ["*"]
          routes:
            - match: {prefix: "/.mesh/ext_authz"}
              direct_response: {status: 404}
              typed_per_filter_config:
                envoy.filters.http.ext_authz:
                  "@type": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthzPerRoute
                  disabled: true
            - match: {prefix: "/.mesh/meter"}
              direct_response: {status: 404}
              typed_per_filter_config:
                envoy.filters.http.ext_authz:
                  "@type": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthzPerRoute
                  disabled: true
            - match: {prefix: "/.mesh/"}
              route: {cluster: #{control}}
              typed_per_filter_config:
                envoy.filters.http.ext_authz:
                  "@type": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthzPerRoute
                  disabled: true
            - match: {prefix: "/"}
              route:
                cluster: #{proxy}
                timeout: 0s
                upgrade_configs: [{upgrade_type: websocket}]
    """
  end

  defp routing(:rds, opts, control, _proxy) do
    """
    rds:
      route_config_name: mesh_routes
      config_source:
        resource_api_version: V3
        api_config_source:
          api_type: REST
          transport_api_version: V3
          cluster_names: [#{control}]
          refresh_delay: #{duration(opts[:refresh_delay_ms] || 500)}
    """
  end

  defp cluster(name, port) do
    """
        - name: #{name}
          type: STATIC
          connect_timeout: 1s
          load_assignment:
            cluster_name: #{name}
            endpoints:
              - lb_endpoints:
                  - endpoint:
                      address:
                        socket_address: {address: 127.0.0.1, port_value: #{port}}
    """
  end
end
