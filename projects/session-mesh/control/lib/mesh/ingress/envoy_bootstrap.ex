defmodule Mesh.Ingress.EnvoyBootstrap do
  @moduledoc "Static Envoy routes and fail-closed HTTP authorization for the mesh listener."

  @doc """
  Render the Envoy bootstrap. The listener binds loopback and trusts no
  forwarding header by default. A pod sidecar sets `:bind_address` and counts
  the proxies in front of it in `:xff_num_trusted_hops`. The admin listener and
  both upstream clusters always stay on loopback.
  """
  @spec yaml(keyword()) :: String.t()
  def yaml(opts \\ []) do
    control = opts[:control_cluster] || "mesh_control"
    proxy = opts[:proxy_cluster] || "mesh_stream_proxy"
    control_port = opts[:control_port] || 4000
    bind_address = opts[:bind_address] || "127.0.0.1"
    xff_hops = opts[:xff_num_trusted_hops] || 0

    unless is_integer(xff_hops) and xff_hops >= 0 do
      raise ArgumentError, "xff_num_trusted_hops must be a non-negative integer"
    end

    """
    node: {id: mesh-gateway, cluster: mesh}
    admin:
      address:
        socket_address: {address: 127.0.0.1, port_value: #{opts[:admin_port] || 9901}}
    static_resources:
      listeners:
        - name: mesh_ingress
          address:
            socket_address: {address: "#{bind_address}", port_value: #{opts[:port] || 8080}}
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
                            # No cookie: Envoy joins separate Cookie fields with a
                            # comma for this check only, so a rewrite of that text
                            # can lose an application cookie. The stream proxy
                            # gets the original fields and strips them.
                            allowed_upstream_headers:
                              patterns:
                                - prefix: x-mesh-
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
    #{cluster(control, control_port, "explicit_http_config: {http_protocol_options: {}}")}#{cluster(proxy, opts[:proxy_port] || 4001, "use_downstream_protocol_config: {http_protocol_options: {}, http2_protocol_options: {}}")}
    """
  end

  # The control listener closes an idle connection after 60 seconds. Envoy must
  # close first, or a request can meet that close and fail with a 503.
  defp cluster(name, port, protocol) do
    """
        - name: #{name}
          type: STATIC
          connect_timeout: 1s
          # The default of 1024 also counts long streams.
          circuit_breakers:
            thresholds:
              - {max_connections: 16384, max_pending_requests: 16384, max_requests: 16384}
          load_assignment:
            cluster_name: #{name}
            endpoints:
              - lb_endpoints:
                  - endpoint:
                      address:
                        socket_address: {address: 127.0.0.1, port_value: #{port}}
          typed_extension_protocol_options:
            envoy.extensions.upstreams.http.v3.HttpProtocolOptions:
              "@type": type.googleapis.com/envoy.extensions.upstreams.http.v3.HttpProtocolOptions
              common_http_protocol_options: {idle_timeout: 30s}
              #{protocol}
    """
  end
end
