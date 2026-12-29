defmodule Mesh.Ingress.EnvoyBootstrapTest do
  use ExUnit.Case, async: true
  alias Mesh.Ingress.EnvoyBootstrap

  test "a sidecar can bind all interfaces and trust proxy hops while upstreams stay on loopback" do
    read = fn opts ->
      {:ok, bootstrap} =
        YamlElixir.read_from_string(EnvoyBootstrap.yaml(opts))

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
        EnvoyBootstrap.yaml(xff_num_trusted_hops: hops)
      end
    end
  end

  test "loopback clusters use a fail-closed HTTP authorization filter" do
    yaml = EnvoyBootstrap.yaml(port: 8443, control_port: 9001, proxy_port: 9002, admin_port: 0)

    assert {:ok, %{"static_resources" => static, "admin" => _}} =
             YamlElixir.read_from_string(yaml)

    assert [control, proxy] = static["clusters"]
    assert control["name"] == "mesh_control" and proxy["name"] == "mesh_stream_proxy"

    options = fn cluster ->
      cluster["typed_extension_protocol_options"]["envoy.extensions.upstreams.http.v3.HttpProtocolOptions"]
    end

    assert options.(control)["explicit_http_config"] == %{"http_protocol_options" => %{}}

    assert options.(proxy)["use_downstream_protocol_config"] ==
             %{"http_protocol_options" => %{}, "http2_protocol_options" => %{}}

    # Bandit closes an idle control connection after 60 seconds. Envoy goes first.
    for cluster <- [control, proxy] do
      assert options.(cluster)["common_http_protocol_options"] == %{"idle_timeout" => "30s"}
      assert [%{"max_connections" => 16_384, "max_requests" => 16_384}] =
               cluster["circuit_breakers"]["thresholds"]
    end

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

    assert [%{"domains" => ["*"], "routes" => [blocked, meter, login, proxy]}] =
             manager["route_config"]["virtual_hosts"]

    assert blocked["direct_response"]["status"] == 404
    assert meter["match"] == %{"prefix" => "/.mesh/meter"}
    assert meter["direct_response"]["status"] == 404
    assert login["typed_per_filter_config"]["envoy.filters.http.ext_authz"]["disabled"]
    assert proxy["route"]["timeout"] == "0s"
    assert proxy["route"]["upgrade_configs"] == [%{"upgrade_type" => "websocket"}]
  end

  test "the public listener sends only /.mesh/ to the control plane" do
    for opts <- [[port: 8080], [port: 8080, envoy_module: [control_socket: "/run/mesh/control.sock"]]] do
      {:ok, %{"static_resources" => %{"listeners" => [listener]}}} =
        YamlElixir.read_from_string(EnvoyBootstrap.yaml(opts))

      [%{"filters" => [%{"typed_config" => manager}]}] = listener["filter_chains"]
      [%{"routes" => routes}] = manager["route_config"]["virtual_hosts"]

      control = for %{"route" => %{"cluster" => "mesh_control"}} = route <- routes, do: route["match"]
      assert control == [%{"prefix" => "/.mesh/"}]

      # These APIs are for callers inside the cluster. The path is the one of the
      # application behind the host, and the authorization applies to it.
      for path <- ["/routes/apps", "/routes/apps/a-brave-otter", "/routes/named/preview", "/mcp"] do
        route = Enum.find(routes, &(&1["match"]["prefix"] && String.starts_with?(path, &1["match"]["prefix"])))
        refute route["route"]["cluster"] in [nil, "mesh_control"]
        refute is_map_key(route, "typed_per_filter_config")
      end
    end
  end

  describe "with the Envoy module" do
    defp module(change \\ []) do
      [envoy_module: [control_socket: "/run/mesh/control.sock"] ++ change, port: 8080]
    end

    defp read(opts) do
      {:ok, bootstrap} = YamlElixir.read_from_string(EnvoyBootstrap.yaml(opts))
      [%{"filter_chains" => [%{"filters" => [%{"typed_config" => manager}]}]}] =
        bootstrap["static_resources"]["listeners"]

      [%{"routes" => routes}] = manager["route_config"]["virtual_hosts"]
      [%{"name" => "mesh_control"} | clusters] = bootstrap["static_resources"]["clusters"]
      {bootstrap, manager, Enum.split(routes, 3), clusters}
    end

    defp http(cluster) do
      cluster["typed_extension_protocol_options"]["envoy.extensions.upstreams.http.v3.HttpProtocolOptions"]
    end

    test "the module and a rate limit are the only filters before the router" do
      {_, manager, {own, routes}, clusters} = read(module(upstream_target_header: "ate-target"))
      limit = "envoy.filters.http.local_ratelimit"
      assert [%{"name" => ^limit}, %{"name" => "mesh_stream_proxy", "typed_config" => filter}, router] = manager["http_filters"]
      assert router["name"] == "envoy.filters.http.router"

      assert Jason.decode!(filter["filter_config"]["value"]) ==
               %{"fast_path" => true, "control_cluster" => "mesh_control", "upstream_target_header" => "ate-target"}

      # The module asks this cluster, and Envoy refuses a setting of a filter that
      # does not exist.
      refute EnvoyBootstrap.yaml(module()) =~ "ext_authz.v3"

      for route <- own do
        assert "/.mesh/" <> _ = route["match"]["prefix"]
        assert %{"mesh_stream_proxy" => %{"disabled" => true}, ^limit => %{"disabled" => true}} = route["typed_per_filter_config"]
        assert map_size(route["typed_per_filter_config"]) == 2
      end

      # Nothing else depends on the warm path.
      {_, thin, {_, thin_routes}, thin_clusters} =
        read(module(fast_path: false, upstream_target_header: "ate-target"))

      assert {routes, clusters} == {thin_routes, thin_clusters}
      assert Map.drop(manager, ["http_filters", "route_config"]) == Map.drop(thin, ["http_filters", "route_config"])
    end

    test "a token bucket comes before the check of a signature" do
      filters = fn change ->
        {_, manager, {own, _}, _} = read(module(change))
        names = Enum.map(manager["http_filters"], & &1["name"])
        overrides = Enum.map(own, &Map.keys(&1["typed_per_filter_config"]))
        {names, overrides, hd(manager["http_filters"])["typed_config"]}
      end

      {_, _, limit} = filters.([])
      always = %{"default_value" => %{"numerator" => 100, "denominator" => "HUNDRED"}}
      assert %{"filter_enabled" => ^always, "filter_enforced" => ^always, "status" => %{"code" => "TooManyRequests"}} = limit
      assert limit["token_bucket"] == %{"max_tokens" => 10_000, "tokens_per_fill" => 2_000, "fill_interval" => "1s"}
      {_, _, limit} = filters.(local_rate_limit: [max_tokens: 5])
      assert limit["token_bucket"] == %{"max_tokens" => 5, "tokens_per_fill" => 2_000, "fill_interval" => "1s"}

      # Envoy refuses a setting of a filter that does not exist.
      {names, overrides, _} = filters.(local_rate_limit: nil)
      assert names == ["mesh_stream_proxy", "envoy.filters.http.router"]
      assert Enum.uniq(overrides) == [["mesh_stream_proxy"]]
      for opts <- [[], module(fast_path: false)], do: refute(EnvoyBootstrap.yaml(opts) =~ "ratelimit")
    end

    test "without the warm path, the filter runs between ext_authz and the router" do
      {bootstrap, manager, {own, routes}, clusters} =
        read(module(fast_path: false, control_uid: 1000, upstream_target_header: "ate-target"))

      library = %{"name" => "mesh_envoy", "do_not_close" => true}

      assert [%{"name" => "envoy.bootstrap.dynamic_modules", "typed_config" => extension}] =
               bootstrap["bootstrap_extensions"]

      assert extension["dynamic_module_config"] == library
      assert extension["extension_name"] == "mesh_control"

      assert extension["extension_config"]["value"] ==
               %{"control_socket" => "/run/mesh/control.sock", "control_uid" => 1000}

      assert manager["delayed_close_timeout"] == "0.1s"

      assert ["envoy.filters.http.ext_authz", "mesh_stream_proxy", "envoy.filters.http.router"] ==
               Enum.map(manager["http_filters"], & &1["name"])

      filter = Enum.at(manager["http_filters"], 1)["typed_config"]
      assert filter["dynamic_module_config"] == library
      assert Jason.decode!(filter["filter_config"]["value"]) == %{"upstream_target_header" => "ate-target"}

      response = hd(manager["http_filters"])["typed_config"]["http_service"]["authorization_response"]
      assert %{"exact" => "x-mesh-envoy-grant"} in response["allowed_upstream_headers"]["patterns"]
      refute %{"exact" => "cookie"} in response["allowed_upstream_headers"]["patterns"]

      for route <- own do
        assert "/.mesh/" <> _ = route["match"]["prefix"]
        assert route["typed_per_filter_config"]["mesh_stream_proxy"]["disabled"] == true
        assert route["typed_per_filter_config"]["envoy.filters.http.ext_authz"]["disabled"] == true
      end

      # A plaintext sandbox gets HTTP/2 only for gRPC.
      assert [
               %{"match" => %{"prefix" => "/", "grpc" => %{}}, "route" => %{"cluster" => "mesh_original_dst_h2"}},
               %{"match" => %{"prefix" => "/"} = every, "route" => %{"cluster" => "mesh_original_dst", "timeout" => "0s"}}
             ] = routes

      assert map_size(every) == 1
      refute Enum.any?(routes, & &1["typed_per_filter_config"])
      assert ["mesh_original_dst", "mesh_original_dst_h2"] == Enum.map(clusters, & &1["name"])

      for cluster <- clusters do
        assert cluster["type"] == "ORIGINAL_DST" and cluster["lb_policy"] == "CLUSTER_PROVIDED"
        assert cluster["original_dst_lb_config"] == %{"use_http_header" => true}
        assert http(cluster)["common_http_protocol_options"] == %{"max_requests_per_connection" => 1}
        refute cluster["transport_socket"]
      end

      assert EnvoyBootstrap.secrets(module()) == []
      assert EnvoyBootstrap.secrets([]) == []
      {_, manager, _, _} = read(module(delayed_close_timeout: "0.2s"))
      assert manager["delayed_close_timeout"] == "0.2s"
    end

    test "a shared router gets verified TLS, HTTP/2 and rotated files" do
      tls = %{ca_file: "/ca/ca.crt", cert_file: "/cert/bundle.pem", key_file: nil, server_name: nil}
      opts = module(upstream_cluster_address: "router.example", upstream_tls: tls)
      {_, _, {_, routes}, [either, h1]} = read(opts)

      assert [%{"route" => %{"cluster" => "mesh_upstream_cluster_h1"}, "match" => websocket}, %{"route" => %{"cluster" => "mesh_upstream_cluster"}}] = routes
      assert [%{"name" => "upgrade"}] = websocket["headers"]
      assert %{"http2_protocol_options" => _} = http(either)["auto_config"]
      assert http(h1)["explicit_http_config"] == %{"http_protocol_options" => %{}}

      for cluster <- [either, h1] do
        assert cluster["type"] == "LOGICAL_DNS"
        assert [%{"lb_endpoints" => [lb]}] = cluster["load_assignment"]["endpoints"]
        assert lb["endpoint"]["address"]["socket_address"] == %{"address" => "router.example", "port_value" => 443}
        context = cluster["transport_socket"]["typed_config"]
        assert context["sni"] == "router.example"
        common = context["common_tls_context"]
        assert common["validation_context_sds_secret_config"]["name"] == "mesh_upstream_ca"
        assert [%{"name" => "mesh_upstream_cert"}] = common["tls_certificate_sds_secret_configs"]
      end

      secrets = Map.new(EnvoyBootstrap.secrets(opts), fn {path, yaml} -> {path, Jason.decode!(yaml)["resources"]} end)
      assert %{"/etc/envoy/mesh_upstream_ca.yaml" => [ca], "/etc/envoy/mesh_upstream_cert.yaml" => [cert]} = secrets

      assert ca["validation_context"] == %{
               "trusted_ca" => %{"filename" => "/ca/ca.crt"},
               "watched_directory" => %{"path" => "/ca"},
               "match_typed_subject_alt_names" => [
                 %{"san_type" => "DNS", "matcher" => %{"exact" => "router.example"}}
               ]
             }

      assert cert["tls_certificate"] == %{
               "certificate_chain" => %{"filename" => "/cert/bundle.pem"},
               "private_key" => %{"filename" => "/cert/bundle.pem"},
               "watched_directory" => %{"path" => "/cert"}
             }

      # Without a client certificate, and with an address.
      opts =
        module(
          upstream_cluster_address: "192.0.2.1",
          upstream_cluster_port: 8443,
          upstream_tls: %{ca_file: "/ca/ca.crt"}
        )

      {_, _, _, [cluster, _]} = read(opts)
      assert cluster["type"] == "STATIC"
      refute cluster["transport_socket"]["typed_config"]["sni"]
      assert [{_, ca}] = EnvoyBootstrap.secrets(opts)
      assert ca =~ "IP_ADDRESS"
    end

    test "an incomplete module fails before Envoy starts" do
      tls = %{ca_file: "/ca", cert_file: nil, key_file: nil, server_name: nil}

      for {options, message} <- [
            {[envoy_module: []], "control_socket"},
            {module(upstream_tls: tls), "server_name"},
            {module(upstream_tls: %{cert_file: "/crt"}, upstream_cluster_address: "a"), "ca_file"}
          ] do
        assert_raise ArgumentError, ~r/#{message}/, fn -> EnvoyBootstrap.yaml(options) end
      end
    end
  end
end
