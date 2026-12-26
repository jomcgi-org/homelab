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
end
