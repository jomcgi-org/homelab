defmodule Mesh.Ingress.EnvoyBootstrap do
  @moduledoc "Static Envoy routes and fail-closed HTTP authorization for the mesh listener."

  @type_url "type.googleapis.com/"
  @http_options "envoy.extensions.upstreams.http.v3.HttpProtocolOptions"
  @rate_limit "envoy.filters.http.local_ratelimit"
  @bucket %{max_tokens: 10_000, tokens_per_fill: 2_000, fill_interval: "1s"}

  @doc """
  Render the Envoy bootstrap. The listener binds loopback and trusts no
  forwarding header by default. A pod sidecar sets `:bind_address` and counts
  the proxies in front of it in `:xff_num_trusted_hops`. The admin listener and
  both upstream clusters always stay on loopback.

  With `:envoy_module`, Envoy sends the streams to the sandboxes itself, and
  there is no cluster for `Mesh.StreamProxy`. The value has these keys:

    * `:control_socket` - the socket of `Mesh.Ingress.EnvoyControl`. Required.
    * `:control_uid` - the user of the control plane, if it is not that of Envoy.
    * `:fast_path` - the module decides warm requests and asks `:control_cluster`
      about the others, so there is no `ext_authz` filter. The default is true.
      It must have the value of `wedges.ingress.envoy_module.fast_path`.
    * `:module_name` - `lib<name>.so`. The default is `mesh_envoy`.
    * `:upstream_target_header` - as in `wedges.ingress`.
    * `:upstream_tls` - as in `wedges.ingress`. See `secrets/1`.
    * `:upstream_cluster_address`, `:upstream_cluster_port` - a shared upstream
      router. The default port is 443 with TLS and 80 without it. Without an
      address, the grant names the address of each sandbox.
    * `:local_rate_limit` - the token bucket before a warm decision, for all
      clients of this Envoy together. It has `:max_tokens`, `:tokens_per_fill` and
      `:fill_interval`, and the default is 10,000, 2,000 and `1s`. Above it, Envoy
      gives a 429 before the module checks a signature. The paths of the mesh do
      not count. `nil` turns it off. Without `:fast_path` there is none, because
      the control plane has a limit for each address.
    * `:delayed_close_timeout` - how long a cut HTTP/1.1 client keeps its socket.
      The default is `0.1s`.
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

    module = module(opts)
    fast = module != nil and module.fast_path
    limit = if module, do: module.rate_limit
    off = own_path(module, fast)
    grant = if module, do: "\n#{pad(28)}- exact: x-mesh-envoy-grant"

    """
    node: {id: mesh-gateway, cluster: mesh}
    admin:
      address:
        socket_address: {address: 127.0.0.1, port_value: #{opts[:admin_port] || 9901}}
    #{if module, do: "bootstrap_extensions: [#{json(control_extension(module))}]\n"}static_resources:
      listeners:
        - name: mesh_ingress
          address:
            socket_address: {address: "#{bind_address}", port_value: #{opts[:port] || 8080}}
          filter_chains:
            - filters:
              - name: envoy.filters.network.http_connection_manager
                typed_config:
                  "@type": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
                  stat_prefix: mesh#{if module, do: "\n#{pad(14)}delayed_close_timeout: #{json(module.delayed_close_timeout)}"}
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
                            direct_response: {status: 404}#{off}
                          - match: {prefix: "/.mesh/meter"}
                            direct_response: {status: 404}#{off}
                          - match: {prefix: "/.mesh/"}
                            route: {cluster: #{control}}#{off}
    #{upstream_routes(module, proxy)}
                  http_filters:
    #{unless fast, do: authorization(control, control_port, grant)}#{if limit, do: "#{pad(16)}- #{json(rate_limit(limit))}\n"}#{if module, do: "#{pad(16)}- #{json(filter(module, control))}\n"}                - name: envoy.filters.http.router
                      typed_config:
                        "@type": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router
      clusters:
    #{cluster(control, control_port, "explicit_http_config: {http_protocol_options: {}}")}#{upstream_clusters(module, proxy, opts[:proxy_port] || 4001)}
    """
  end

  @doc """
  The files that deliver the upstream certificates, as `{path, yaml}`. Write them
  before Envoy starts. Envoy reads rotated certificates only if a secret names
  them, and then a change of their directory is enough.
  """
  @spec secrets(keyword()) :: [{Path.t(), String.t()}]
  def secrets(opts) do
    with %{tls: tls} when tls != nil <- module(opts) do
      certificate =
        if tls.cert_file do
          %{
            tls_certificate: %{
              certificate_chain: %{filename: tls.cert_file},
              # Without a key file, the certificate file is a combined bundle.
              private_key: %{filename: tls.key_file || tls.cert_file},
              watched_directory: %{path: Path.dirname(tls.cert_file)}
            }
          }
        end

      authority = %{
        validation_context: %{
          trusted_ca: %{filename: tls.ca_file},
          watched_directory: %{path: Path.dirname(tls.ca_file)},
          match_typed_subject_alt_names: [
            %{san_type: if(ip?(tls.server_name), do: "IP_ADDRESS", else: "DNS"), matcher: %{exact: tls.server_name}}
          ]
        }
      }

      for {name, secret} <- [{"mesh_upstream_cert", certificate}, {"mesh_upstream_ca", authority}],
          secret != nil do
        type = @type_url <> "envoy.extensions.transport_sockets.tls.v3.Secret"
        {secret_path(tls, name), json(%{resources: [Map.merge(secret, %{"@type": type, name: name})]})}
      end
    else
      _ -> []
    end
  end

  # The filter that asks `Mesh.Router` about each request.
  defp authorization(control, control_port, grant) do
    """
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
                            # can lose an application cookie. The stream proxy or
                            # the module gets the original fields and strips them.
                            allowed_upstream_headers:
                              patterns:
                                - prefix: x-mesh-#{grant}
                                - exact: traceparent
                            allowed_upstream_headers_to_append:
                              patterns: [{exact: tracestate}]
                            allowed_client_headers_on_success:
                              patterns:
                                - exact: content-security-policy
                                - exact: x-robots-tag
                                - exact: set-cookie
    """
  end

  # The mesh answers its own paths, so no filter decides about them.
  defp own_path(module, fast) do
    authz = %{"@type": @type_url <> "envoy.extensions.filters.http.ext_authz.v3.ExtAuthzPerRoute", disabled: true}

    filters =
      if(fast, do: [], else: [{"envoy.filters.http.ext_authz", authz}]) ++
        if(module && module.rate_limit, do: [{@rate_limit, disabled()}], else: []) ++
        if(module, do: [{"mesh_stream_proxy", disabled()}], else: [])

    Enum.map_join([{"typed_per_filter_config", nil} | filters], fn
      {name, nil} -> "\n#{pad(24)}#{name}:"
      {name, config} -> "\n#{pad(26)}#{name}: #{json(config)}"
    end)
  end

  defp module(opts) do
    if module = opts[:envoy_module] do
      module = Map.new(module)
      address = module[:upstream_cluster_address]
      tls = tls(module[:upstream_tls], address, opts[:secrets_dir] || "/etc/envoy")

      unless is_binary(module[:control_socket]) do
        raise ArgumentError, "envoy_module needs control_socket"
      end

      fast = Map.get(module, :fast_path, true)
      bucket = Map.get(module, :local_rate_limit, %{})

      %{
        control_socket: module.control_socket,
        control_uid: module[:control_uid],
        fast_path: fast,
        rate_limit: if(fast && bucket, do: Map.merge(@bucket, Map.new(bucket))),
        name: module[:module_name] || "mesh_envoy",
        target_header: module[:upstream_target_header],
        delayed_close_timeout: module[:delayed_close_timeout] || "0.1s",
        address: address,
        port: module[:upstream_cluster_port] || if(tls, do: 443, else: 80),
        tls: tls
      }
    end
  end

  defp tls(files, address, dir) do
    files = Map.new(files || %{})

    if Enum.any?(Map.values(files)) do
      server_name = files[:server_name] || address

      cond do
        is_nil(files[:ca_file]) ->
          raise ArgumentError, "envoy_module needs upstream_tls.ca_file for TLS"

        # Envoy has one server name for each cluster, not for each address.
        is_nil(server_name) ->
          raise ArgumentError,
                "envoy_module needs upstream_tls.server_name without upstream_cluster_address"

        true ->
          %{
            ca_file: files.ca_file,
            cert_file: files[:cert_file],
            key_file: files[:key_file],
            server_name: server_name,
            dir: dir
          }
      end
    end
  end

  defp secret_path(tls, name), do: Path.join(tls.dir, name <> ".yaml")

  # JSON is also YAML, and it quotes each value.
  defp json(value), do: Jason.encode!(value)
  defp pad(columns), do: String.duplicate(" ", columns)
  defp ip?(host), do: match?({:ok, _}, :inet.parse_strict_address(String.to_charlist(host)))

  defp disabled, do: %{"@type": @type_url <> "envoy.config.route.v3.FilterConfig", disabled: true}

  # The module stays loaded, because its control threads run its code.
  defp library(module), do: %{name: module.name, do_not_close: true}

  defp control_extension(module) do
    config = %{control_socket: module.control_socket}
    config = if module.control_uid, do: Map.put(config, :control_uid, module.control_uid), else: config

    %{
      name: "envoy.bootstrap.dynamic_modules",
      typed_config: %{
        "@type":
          @type_url <>
            "envoy.extensions.bootstrap.dynamic_modules.v3.DynamicModuleBootstrapExtension",
        dynamic_module_config: library(module),
        extension_name: "mesh_control",
        extension_config: %{"@type": @type_url <> "google.protobuf.Struct", value: config}
      }
    }
  end

  # A bad signature costs an Ed25519 check, so this comes before the module. All
  # workers share the bucket. The module counts each 429 for the metrics.
  defp rate_limit(bucket) do
    always = %{default_value: %{numerator: 100, denominator: "HUNDRED"}}

    %{
      name: @rate_limit,
      typed_config: %{
        "@type": @type_url <> "envoy.extensions.filters.http.local_ratelimit.v3.LocalRateLimit",
        stat_prefix: "mesh_fast_path",
        status: %{code: "TooManyRequests"},
        token_bucket: bucket,
        filter_enabled: always,
        filter_enforced: always
      }
    }
  end

  defp filter(module, control) do
    config = if module.fast_path, do: %{fast_path: true, control_cluster: control}, else: %{}

    config =
      if module.target_header,
        do: Map.put(config, :upstream_target_header, module.target_header),
        else: config

    %{
      name: "mesh_stream_proxy",
      typed_config: %{
        "@type":
          @type_url <> "envoy.extensions.filters.http.dynamic_modules.v3.DynamicModuleFilter",
        dynamic_module_config: library(module),
        filter_name: "mesh_stream_proxy",
        filter_config: %{"@type": @type_url <> "google.protobuf.StringValue", value: json(config)}
      }
    }
  end

  defp upstream_routes(nil, proxy) do
    """
                          - match: {prefix: "/"}
                            route:
                              cluster: #{proxy}
                              timeout: 0s
                              upgrade_configs: [{upgrade_type: websocket}]\
    """
  end

  # Mesh.StreamProxy selects the protocol for each request, and an Envoy cluster
  # has one. TLS negotiates it, but a WebSocket needs HTTP/1.1. Without TLS, only
  # gRPC gets HTTP/2.
  defp upstream_routes(module, _) do
    {match, protocol} =
      if module.tls,
        do:
          {%{headers: [%{name: "upgrade", string_match: %{exact: "websocket", ignore_case: true}}]}, "h1"},
        else: {%{grpc: %{}}, "h2"}

    Enum.map_join([{match, "_" <> protocol}, {%{}, ""}], "\n", fn {match, suffix} ->
      route = %{
        match: Map.put(match, :prefix, "/"),
        route: %{
          cluster: upstream_name(module) <> suffix,
          timeout: "0s",
          upgrade_configs: [%{upgrade_type: "websocket"}]
        }
      }

      pad(22) <> "- " <> json(route)
    end)
  end

  defp upstream_name(%{address: nil}), do: "mesh_original_dst"
  defp upstream_name(_), do: "mesh_upstream_cluster"

  defp upstream_clusters(nil, proxy, port) do
    cluster(proxy, port, "use_downstream_protocol_config: {http_protocol_options: {}, http2_protocol_options: {}}")
  end

  defp upstream_clusters(module, _, _) do
    h1 = %{explicit_http_config: %{http_protocol_options: %{}}}
    h2 = %{explicit_http_config: %{http2_protocol_options: %{}}}
    either = %{auto_config: %{http_protocol_options: %{}, http2_protocol_options: %{}}}

    protocols =
      if module.tls,
        do: [{"", either, nil}, {"_h1", h1, ["http/1.1"]}],
        else: [{"", h1, nil}, {"_h2", h2, nil}]

    for {suffix, protocol, alpn} <- protocols, into: "" do
      cluster =
        %{
          name: upstream_name(module) <> suffix,
          connect_timeout: "5s",
          circuit_breakers: %{
            thresholds: [
              %{max_connections: 16_384, max_pending_requests: 16_384, max_requests: 16_384}
            ]
          },
          typed_extension_protocol_options: %{
            @http_options =>
              Map.merge(protocol, %{
                "@type": @type_url <> @http_options,
                common_http_protocol_options: connection_options(module)
              })
          }
        }
        |> Map.merge(endpoints(module, suffix))
        |> Map.merge(transport(module.tls, alpn))

      pad(4) <> "- " <> json(cluster) <> "\n"
    end
  end

  # A sandbox can tie state to a connection, so two callers never share one. A
  # proxy in front of Envoy can put many callers on one connection, so the
  # connection of the client does not separate them. A shared router expects it.
  defp connection_options(%{address: nil}), do: %{max_requests_per_connection: 1}
  # As in Mesh.UpstreamPool: close before a server with a short limit does.
  defp connection_options(%{tls: nil}), do: %{idle_timeout: "4s"}
  # A connection keeps the certificates of its handshake, so limit its life. Open
  # streams stay on it until they end.
  defp connection_options(_), do: %{idle_timeout: "30s", max_connection_duration: "600s"}

  defp endpoints(%{address: nil}, _) do
    %{
      type: "ORIGINAL_DST",
      lb_policy: "CLUSTER_PROVIDED",
      original_dst_lb_config: %{use_http_header: true}
    }
  end

  defp endpoints(%{address: address, port: port} = module, suffix) do
    endpoint = %{address: %{socket_address: %{address: address, port_value: port}}}

    kind =
      if ip?(address),
        do: %{type: "STATIC"},
        else: %{type: "LOGICAL_DNS", dns_lookup_family: "V4_PREFERRED"}

    Map.put(kind, :load_assignment, %{
      cluster_name: upstream_name(module) <> suffix,
      endpoints: [%{lb_endpoints: [%{endpoint: endpoint}]}]
    })
  end

  defp transport(nil, _), do: %{}

  defp transport(tls, alpn) do
    secret = fn name ->
      %{
        name: name,
        sds_config: %{
          path_config_source: %{path: secret_path(tls, name)},
          resource_api_version: "V3"
        }
      }
    end

    common = %{
      # Envoy stops at TLS 1.2 for an upstream, and there it refuses a P-384
      # certificate unless the curves have P-384.
      tls_params: %{
        tls_maximum_protocol_version: "TLSv1_3",
        ecdh_curves: ["X25519MLKEM768", "X25519", "P-256", "P-384"]
      },
      validation_context_sds_secret_config: secret.("mesh_upstream_ca")
    }

    common = if alpn, do: Map.put(common, :alpn_protocols, alpn), else: common

    common =
      if tls.cert_file,
        do: Map.put(common, :tls_certificate_sds_secret_configs, [secret.("mesh_upstream_cert")]),
        else: common

    context = %{
      "@type": @type_url <> "envoy.extensions.transport_sockets.tls.v3.UpstreamTlsContext",
      common_tls_context: common
    }

    # SNI has no form for an address.
    context = if ip?(tls.server_name), do: context, else: Map.put(context, :sni, tls.server_name)
    %{transport_socket: %{name: "envoy.transport_sockets.tls", typed_config: context}}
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
