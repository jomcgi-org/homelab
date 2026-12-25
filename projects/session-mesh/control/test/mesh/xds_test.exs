defmodule Mesh.XDSTest do
  use ExUnit.Case, async: true
  alias Mesh.{RouteSync, XDS, XdsSup}
  alias Mesh.Ingress.Hostname

  @opts [
    name: __MODULE__.Supervisor,
    route_sync: __MODULE__.Sync,
    route_table: __MODULE__.Routes,
    xds: __MODULE__.Discovery,
    pg: __MODULE__.PG,
    listener_port: 8443,
    local_dev_only: true,
    experimental_rds: true,
    ttl_ms: 1_250
  ]
  @type_url "type.googleapis.com/envoy.config.route.v3.RouteConfiguration"

  setup do
    start_supervised!({XdsSup, @opts})

    {:ok, route} =
      RouteSync.put_route(
        %{shard: "a1", route_id: Hostname.mint_route_id(), tenant_id: "t"},
        @opts
      )

    %{route: route}
  end

  test "exact host and port route to the stream proxy, while the fallback denies", %{route: route} do
    config = XDS.build_route_config(@opts)
    assert config.ttl == "1.250s"
    assert %{name: "mesh_routes", virtual_hosts: [app, fallback]} = config.route_config
    assert app.domains == [route.hostname, route.hostname <> ":8443"]
    assert [%{header: %{key: "X-Robots-Tag", value: "noindex"}}] = app.response_headers_to_add
    assert [blocked, meter, login, proxy] = app.routes
    assert blocked.match.prefix == "/.mesh/ext_authz" and blocked.direct_response.status == 404
    assert meter.match.prefix == "/.mesh/meter" and meter.direct_response.status == 404
    assert login.match.prefix == "/.mesh/" and login.route.cluster == "mesh_control"
    assert login.typed_per_filter_config["envoy.filters.http.ext_authz"]["disabled"]
    assert proxy.match.prefix == "/"

    assert proxy.route == %{
             cluster: "mesh_stream_proxy",
             timeout: "0s",
             upgrade_configs: [%{upgrade_type: "websocket"}]
           }

    assert fallback.domains == ["*"]
    assert fallback.routes == [%{match: %{prefix: "/"}, direct_response: %{status: 404}}]
  end

  test "the client receives a v3 resource or a 304 on an unchanged version", %{route: route} do
    request = %{"node" => %{"id" => "gateway"}, "resource_names" => ["mesh_routes"]}

    assert {:ok, %{"type_url" => @type_url, "version_info" => version, "resources" => [resource]}} =
             XDS.handle_rds_request(request, @opts)

    assert resource["@type"] == @type_url
    assert resource.name == "mesh_routes"
    assert version == RouteSync.encode_version(RouteSync.version_vector(@opts))
    request = Map.put(request, "version_info", version)
    assert :not_modified = XDS.handle_rds_request(request, @opts)

    assert {:ok, %{"version_info" => ^version}} =
             XDS.handle_rds_request(request, [force: true] ++ @opts)

    assert {:ok, %{"resources" => []}} =
             XDS.handle_rds_request(%{"resource_names" => ["other"]}, @opts)

    assert %{
             "resources" => [
               %{
                 "@type" => "type.googleapis.com/envoy.service.discovery.v3.Resource",
                 "version" => ^version,
                 "resource" => ^resource,
                 "ttl" => "1.250s"
               }
             ]
           } =
             XDS.build_ttl_discovery_response(@opts)

    {:ok, _} = RouteSync.revoke_route("t", route.route_id, @opts)

    assert {:ok, %{"version_info" => newer, "resources" => [after_revoke]}} =
             XDS.handle_rds_request(request, @opts)

    assert newer > version
    assert [%{domains: ["*"]}] = after_revoke.virtual_hosts
  end

  test "versions stay ordered across digit boundaries, owner changes and unsynced kills" do
    versions =
      for n <- 1..12 do
        RouteSync.merge_remote_snapshot("peer", n, [], [], @opts)
        XDS.build_route_config(@opts).version_info
      end

    assert versions == Enum.sort(Enum.uniq(versions))

    RouteSync.merge_remote_snapshot(
      "peer",
      1,
      [],
      [%{kind: :tenant, tenant_id: "t", revocation_version: 1}],
      @opts
    )

    result = XDS.build_route_config(@opts)
    assert result.version_info > List.last(versions)
    assert [%{domains: ["*"]}] = result.route_config.virtual_hosts
  end

  test "production cannot serve or bootstrap experimental discovery" do
    for flag <- [:experimental_rds, :local_dev_only] do
      opts = Keyword.delete(@opts, flag)
      assert {:error, :disabled} = XDS.handle_rds_request(%{}, opts)
      assert_raise ArgumentError, fn -> XDS.envoy_bootstrap_yaml(:rds, opts) end
    end
  end

  test "a sidecar can bind all interfaces and trust proxy hops while upstreams stay on loopback" do
    read = fn opts ->
      {:ok, bootstrap} =
        YamlElixir.read_from_string(XDS.envoy_bootstrap_yaml(:ext_authz, opts))

      %{"admin" => admin, "static_resources" => static} = bootstrap
      [%{"address" => %{"socket_address" => bind}, "filter_chains" => [chain]}] = static["listeners"]
      [%{"typed_config" => manager}] = chain["filters"]

      upstreams =
        for %{"load_assignment" => %{"endpoints" => [%{"lb_endpoints" => [lb]}]}} <-
              static["clusters"],
            do: lb["endpoint"]["address"]["socket_address"]["address"]

      assert admin["address"]["socket_address"]["address"] == "127.0.0.1"
      assert upstreams == ["127.0.0.1", "127.0.0.1"]
      assert manager["use_remote_address"]
      {bind, manager["xff_num_trusted_hops"]}
    end

    assert read.(port: 8080) == {%{"address" => "127.0.0.1", "port_value" => 8080}, 0}

    assert read.(port: 8080, bind_address: "0.0.0.0", xff_num_trusted_hops: 1) ==
             {%{"address" => "0.0.0.0", "port_value" => 8080}, 1}

    for hops <- [-1, "1", 1.0] do
      assert_raise ArgumentError, fn ->
        XDS.envoy_bootstrap_yaml(:ext_authz, xff_num_trusted_hops: hops)
      end
    end
  end

  test "both modes use loopback clusters and a fail-closed HTTP authorization filter" do
    for mode <- [:ext_authz, :rds] do
      yaml =
        XDS.envoy_bootstrap_yaml(
          mode,
          [control_port: 9001, proxy_port: 9002, admin_port: 0] ++ @opts
        )

      assert {:ok, %{"static_resources" => static, "admin" => _}} =
               YamlElixir.read_from_string(yaml)

      assert [control, proxy] = static["clusters"]
      assert control["name"] == "mesh_control" and proxy["name"] == "mesh_stream_proxy"
      refute control["typed_extension_protocol_options"]
      protocols = proxy["typed_extension_protocol_options"]["envoy.extensions.upstreams.http.v3.HttpProtocolOptions"]
      assert %{"http_protocol_options" => %{}, "http2_protocol_options" => %{}} =
               protocols["use_downstream_protocol_config"]

      for {cluster, port} <- [{control, 9001}, {proxy, 9002}] do
        assert cluster["type"] == "STATIC"
        [endpoint] = cluster["load_assignment"]["endpoints"]
        [lb] = endpoint["lb_endpoints"]

        assert lb["endpoint"]["address"]["socket_address"] == %{
                 "address" => "127.0.0.1",
                 "port_value" => port
               }
      end

      [listener] = static["listeners"]
      assert listener["address"]["socket_address"]["port_value"] == 8443
      [%{"filters" => [%{"typed_config" => manager}]}] = listener["filter_chains"]
      [auth, router] = manager["http_filters"]
      assert auth["name"] == "envoy.filters.http.ext_authz"
      assert router["name"] == "envoy.filters.http.router"
      assert auth["typed_config"]["failure_mode_allow"] == false
      assert auth["typed_config"]["status_on_error"]["code"] == "ServiceUnavailable"
      service = auth["typed_config"]["http_service"]
      assert service["server_uri"]["cluster"] == "mesh_control"
      assert service["path_prefix"] == "/.mesh/ext_authz"
      assert manager["use_remote_address"]
      assert manager["xff_num_trusted_hops"] == 0
      assert %{"exact" => "x-envoy-external-address"} in
               service["authorization_request"]["allowed_headers"]["patterns"]

      for key <-
            ~w(allowed_upstream_headers allowed_upstream_headers_to_append allowed_client_headers_on_success),
          do: assert(is_list(service["authorization_response"][key]["patterns"]))

      if mode == :rds do
        assert manager["rds"]["route_config_name"] == "mesh_routes"

        assert %{
                 "api_type" => "REST",
                 "transport_api_version" => "V3",
                 "cluster_names" => ["mesh_control"]
               } =
                 manager["rds"]["config_source"]["api_config_source"]
      else
        assert [%{"domains" => ["*"], "routes" => [blocked, meter, login, proxy]}] =
                 manager["route_config"]["virtual_hosts"]

        assert blocked["direct_response"]["status"] == 404
        assert meter["match"] == %{"prefix" => "/.mesh/meter"}
        assert meter["direct_response"]["status"] == 404
        assert login["typed_per_filter_config"]["envoy.filters.http.ext_authz"]["disabled"]
        assert proxy["route"]["timeout"] == "0s"
        assert proxy["route"]["upgrade_configs"] == [%{"upgrade_type" => "websocket"}]
      end
    end
  end
end
