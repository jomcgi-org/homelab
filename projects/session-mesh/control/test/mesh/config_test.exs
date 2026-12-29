defmodule Mesh.ConfigTest do
  use ExUnit.Case, async: true

  alias Mesh.{Config, OptInSup}

  test "empty and struct inputs preserve the local coordination defaults" do
    config = Config.default()
    assert Config.validate(%{}) == {:ok, config}
    assert Config.validate(config) == {:ok, config}
    assert config.wedges.coordination.enabled
    refute config.wedges.ingress.enabled
    assert config.http.ip == {127, 0, 0, 1}
    assert config.limits.max_payload_bytes == 65_536
    assert config.limits.http_attachment_lease_ms == 10_000
    assert config.wedges.ingress.endpoint_ttl_ms == 5_000
    assert config.limits.max_sessions == 1_000
    assert config.audit.fail_closed_actions == [:policy_reload, :explain, :admin]
    assert Enum.all?(config.extensions, fn {_name, feature} -> not feature.enabled end)
  end

  @tag :tmp_dir
  test "file and string YAML use the same schema and retain omitted defaults", %{tmp_dir: dir} do
    yaml = """
    cluster: {data_region: eu-west-1}
    wedges:
      ingress:
        enabled: true
        mode: ext_authz
        local_dev_only: true
        endpoint_ttl_ms: 0
        auth_host: auth.example.net
        sandbox_domain: apps.localhost
    extensions:
      meter: {bucket_pct: 25, outage_fallback_units: 0, charge_token_mint_zones: [broker], charge_handle_admit_zones: [edge]}
    adapters:
      runtime: {transport: grpc, endpoint: "unix:///run/mesh/runtime.sock"}
      mailbox_store: {backend: jetstream}
      route_store: {backend: postgres}
    http: {ip: "::1", port: 4001}
    audit: {fail_closed_actions: [policy_reload, explain, admin]}
    """

    path = Path.join(dir, "mesh.yaml")
    assert {:error, _} = Config.load_yaml(path)
    File.write!(path, yaml)
    on_exit(fn -> File.rm!(path) end)
    assert {:ok, config} = Config.from_yaml(yaml)
    assert {:ok, ^config} = Config.load_yaml(path)
    assert config.cluster.data_region == "eu-west-1"
    assert config.wedges.ingress.mode == :ext_authz
    assert config.wedges.ingress.endpoint_ttl_ms == 0
    assert config.wedges.ingress.interstitial_enabled
    assert config.adapters.runtime.transport == :grpc
    assert config.adapters.mailbox_store.backend == :jetstream
    assert config.adapters.route_store.backend == :postgres
    assert config.extensions.meter.bucket_pct == 25
    assert config.extensions.meter.charge_token_mint_zones == ["broker"]
    assert config.extensions.meter.charge_handle_admit_zones == ["edge"]
    assert Config.default().extensions.meter.charge_token_mint_zones == []
    assert Config.default().extensions.meter.charge_handle_admit_zones == []
    assert config.http.ip == {0, 0, 0, 0, 0, 0, 0, 1}
    assert config.http.port == 4001
    assert {:error, _} = Config.from_yaml("limits: [")
  end

  test "enforces strict revocation, lease and refresh bounds even with leases disabled" do
    for settings <- [
          %{cluster: %{net_ticktime_ms: 20_000}},
          %{cluster: %{revocation_bound_ms: 20_000}},
          %{extensions: %{rate_lease: %{ttl_ms: 9_999}}},
          %{extensions: %{rate_lease: %{refresh_ms: 20_000}}},
          %{cluster: %{net_ticktime_ms: 0}}
        ] do
      assert {:error, [_ | _]} = Config.validate(settings)
    end
  end

  test "rejects nonpositive limits and reports each invalid field" do
    limits = Config.default().limits

    for value <- [0, -1, 0.5, nil, "1"] do
      assert {:error, errors} =
               Config.validate(%{limits: Map.new(limits, fn {k, _} -> {k, value} end)})

      assert length(errors) == map_size(limits)

      for key <- Map.keys(limits),
          do: assert(Enum.any?(errors, &String.contains?(&1, "limits.#{key}")))
    end
  end

  test "a cold wake can wait longer than a blocked request, never shorter" do
    limits = Config.default().limits
    assert {limits.wake_timeout_ms, limits.cold_wake_timeout_ms} == {15_000, 90_000}

    for {wake, cold, valid} <- [{100, 100, true}, {100, 101, true}, {101, 100, false}] do
      result = Config.validate(%{limits: %{wake_timeout_ms: wake, cold_wake_timeout_ms: cold}})
      assert match?({:ok, _}, result) == valid
    end
  end

  test "rejects unknown or ambiguous fields and invalid enum, type and range values" do
    for invalid <- [
          [],
          %{"http" => %{}, http: %{}},
          %{limits: nil},
          %{cluster: %{data_region: " "}},
          %{extensions: %{meter: %{bucket_pct: 0}}},
          %{extensions: %{meter: %{bucket_pct: 26}}},
          %{extensions: %{meter: %{outage_fallback_units: -1}}},
          %{extensions: %{meter: %{charge_token_mint_zones: "broker"}}},
          %{extensions: %{meter: %{charge_token_mint_zones: nil}}},
          %{extensions: %{meter: %{charge_token_mint_zones: ["*"]}}},
          %{extensions: %{meter: %{charge_token_mint_zones: ["broker", 1]}}},
          %{extensions: %{meter: %{charge_token_mint_zones: ["broker", "broker"]}}},
          %{extensions: %{meter: %{charge_handle_admit_zones: "edge"}}},
          %{extensions: %{meter: %{charge_handle_admit_zones: ["*"]}}},
          %{extensions: %{meter: %{charge_handle_admit_zones: ["edge", "edge"]}}},
          %{extensions: %{room: %{enabled: "true"}}},
          %{wedges: %{ingress: %{mode: "router"}}},
          %{wedges: %{ingress: %{mode: :unsupported, local_dev_only: true}}},
          %{wedges: %{ingress: %{endpoint_ttl_ms: -1}}},
          %{wedges: %{ingress: %{oidc_client_id: "missing-provider"}}},
          %{wedges: %{ingress: %{sandbox_domain: "https://bad.domain/"}}},
          %{wedges: %{ingress: %{sandbox_domain: "apps..example.net"}}},
          %{wedges: %{ingress: %{unknown: false}}},
          %{adapters: %{runtime: %{transport: :http}}},
          %{adapters: %{mailbox_store: %{backend: :redis}}},
          %{adapters: %{route_store: %{backend: :jetstream}}},
          %{adapters: %{runtime: %{endpoint: 42}}},
          %{audit: %{fail_closed_actions: [:notify]}},
          %{audit: %{fail_closed_actions: []}},
          %{http: %{port: 65_536}},
          %{http: %{ip: "host.invalid"}},
          %{http: %{ip: {300, 0, 0, 1}}}
        ] do
      assert {:error, [_ | _]} = Config.validate(invalid)
    end
  end

  test "launch zones are off by default and hold plain zone names" do
    validate = fn zones -> Config.validate(%{wedges: %{ingress: %{launch_zones: zones}}}) end
    assert Config.default().wedges.ingress.launch_zones == []

    for zones <- [[], ["apps"], ["apps", "team.apps_2"]] do
      assert {:ok, config} = validate.(zones)
      assert config.wedges.ingress.launch_zones == zones
    end

    for zones <- [nil, "apps", %{}, [""], [" "], ["a b"], ["a\n"], ["a/b"], [1], [nil],
                  ["apps", "apps"], [<<255>>], ["é"], ["a:b"], ["x\"><script>&"],
                  [String.duplicate("a", 65)]] do
      assert {:error, [_ | _]} = validate.(zones)
    end
  end

  test "word IDs and named routes are off by default" do
    ingress = Config.default().wedges.ingress
    assert ingress.route_id_format == :hex
    assert ingress.named_routes == %{enabled: false, claim_zones: [], reserved_aliases: []}
    validate = fn ingress -> Config.validate(%{wedges: %{ingress: ingress}}) end

    for format <- [:words, "words"] do
      assert {:ok, config} = validate.(%{route_id_format: format})
      assert config.wedges.ingress.route_id_format == :words
      assert Config.validate(config) == {:ok, config}
    end

    named = %{enabled: true, claim_zones: ["apps", "team.a"], reserved_aliases: ["billing-ui", "x"]}
    assert {:ok, config} = validate.(%{named_routes: named})
    assert config.wedges.ingress.named_routes == named
    assert {:ok, config} = validate.(%{named_routes: %{enabled: true}})
    assert config.wedges.ingress.named_routes.claim_zones == []

    for format <- [nil, "", "uuid", "WORDS", 1],
        do: assert({:error, [_ | _]} = validate.(%{route_id_format: format}))

    for bad <- [
          %{claim_zones: ["apps"]},
          %{reserved_aliases: ["billing-ui"]},
          %{enabled: "yes"},
          %{enabled: true, claim_zones: nil},
          %{enabled: true, claim_zones: ["a b"]},
          %{enabled: true, claim_zones: ["apps", "apps"]},
          %{enabled: true, reserved_aliases: ["Up"]},
          %{enabled: true, reserved_aliases: ["a.b"]},
          %{enabled: true, reserved_aliases: ["-a"]},
          %{enabled: true, reserved_aliases: ["a\n"]},
          %{enabled: true, reserved_aliases: ["x", "x"]},
          %{enabled: true, reserved_aliases: [String.duplicate("a", 64)]},
          %{enabled: true, unknown: 1}
        ] do
      assert {:error, [_ | _]} = validate.(%{named_routes: bad})
    end
  end

  test "app routes are off by default and name each managed zone" do
    assert Config.default().wedges.ingress.app_routes == %{enabled: false, managed_zones: %{}}

    validate = fn routes, format ->
      Config.validate(%{wedges: %{ingress: %{app_routes: routes, route_id_format: format}}})
    end

    zones = %{"bridge" => ["apps", "team.a"], "other" => ["apps"]}
    assert {:ok, config} = validate.(%{enabled: true, managed_zones: zones}, "words")
    assert config.wedges.ingress.app_routes == %{enabled: true, managed_zones: zones}
    assert Config.validate(config) == {:ok, config}
    assert {:ok, _} = validate.(%{enabled: true}, "words")

    yaml = """
    wedges:
      ingress:
        route_id_format: "words"
        app_routes:
          enabled: true
          managed_zones: {"bridge":["apps","team.a"],"other":["apps"]}
    """

    assert Config.from_yaml(yaml) == {:ok, config}

    # The zones do nothing without the switch, and a hex ID gives no route here.
    assert {:error, ["ingress.app_routes.managed_zones requires app_routes.enabled"]} =
             validate.(%{managed_zones: zones}, "words")

    assert {:error, ["ingress.app_routes.enabled requires route_id_format words"]} =
             validate.(%{enabled: true, managed_zones: zones}, "hex")

    for bad <- [
          nil,
          [],
          "bridge",
          %{"" => ["apps"]},
          %{" " => ["apps"]},
          %{nil => ["apps"]},
          %{1 => ["apps"]},
          %{"a b" => ["apps"]},
          %{"bridge" => nil},
          %{"bridge" => []},
          %{"bridge" => "apps"},
          %{"bridge" => %{}},
          %{"bridge" => [""]},
          %{"bridge" => ["a b"]},
          %{"bridge" => ["apps", "apps"]},
          %{"bridge" => ["human_operator"]},
          %{"bridge" => ["apps"], "other" => ["apps", "human_operator"]}
        ] do
      assert {:error, ["invalid value for wedges.ingress.app_routes.managed_zones"]} =
               validate.(%{enabled: true, managed_zones: bad}, "words")
    end

    assert {:error, [_ | _]} = validate.(%{enabled: "yes"}, "words")
    assert {:error, [_ | _]} = validate.(%{enabled: true, unknown: 1}, "words")
  end

  test "the launcher starts only with launch zones" do
    children = fn zones ->
      {:ok, config} =
        Config.validate(%{
          wedges: %{ingress: %{enabled: true, auth_host: "auth.example.net", launch_zones: zones}}
        })

      {:ok, {_, children}} = OptInSup.init(config: config)
      Enum.map(children, & &1.id)
    end

    assert Mesh.Ingress.Login in children.([])
    refute Mesh.Ingress.Launcher in children.([])
    assert Mesh.Ingress.Launcher in children.(["apps"])
  end

  test "the upstream target header is off by default and normalized" do
    ingress = Config.default().wedges.ingress
    assert ingress.upstream_target_header == nil
    assert ingress.upstream_tls == %{ca_file: nil, cert_file: nil, key_file: nil, server_name: nil}

    for {value, expected} <- [
          {nil, nil},
          {"", nil},
          {"X-Target-Actor", "x-target-actor"},
          {String.duplicate("a", 64), String.duplicate("a", 64)}
        ] do
      assert {:ok, config} = Config.validate(%{wedges: %{ingress: %{upstream_target_header: value}}})
      assert config.wedges.ingress.upstream_target_header == expected
      assert Config.validate(config) == {:ok, config}
    end

    for value <- [
          " ",
          "-target",
          "target_actor",
          "target actor",
          "target:",
          "target\r\nx-evil",
          "target\n",
          ":path",
          String.duplicate("a", 65),
          42,
          true,
          "Host",
          "connection",
          "Authorization",
          "cookie",
          "transfer-encoding",
          "te",
          "content-length",
          "proxy-authorization",
          "sec-websocket-key",
          "x-forwarded-for",
          "X-Mesh-Route-Id"
        ] do
      assert {:error, ["invalid value for wedges.ingress.upstream_target_header"]} ==
               Config.validate(%{wedges: %{ingress: %{upstream_target_header: value}}})
    end
  end

  test "upstream TLS accepts a bundle or a key pair and rejects a key alone" do
    validate = fn tls -> Config.validate(%{wedges: %{ingress: %{upstream_tls: tls}}}) end

    assert {:ok, config} =
             Config.from_yaml("""
             wedges:
               ingress:
                 upstream_target_header: x-target-actor
                 upstream_tls:
                   ca_file: /run/ca/trust-bundle.pem
                   cert_file: /run/cert/credential-bundle.pem
                   server_name: router.team.svc
             """)

    assert config.wedges.ingress.upstream_tls == %{
             ca_file: "/run/ca/trust-bundle.pem",
             cert_file: "/run/cert/credential-bundle.pem",
             key_file: nil,
             server_name: "router.team.svc"
           }

    assert {:ok, _} = validate.(%{})
    assert {:ok, _} = validate.(%{ca_file: "/ca"})
    assert {:ok, _} = validate.(%{cert_file: "/crt", key_file: "/key"})

    assert {:error, ["ingress.upstream_tls.key_file requires cert_file"]} =
             validate.(%{ca_file: "/ca", key_file: "/key"})

    for tls <- [
          nil,
          "/ca",
          %{ca_file: ""},
          %{ca_file: 1},
          %{cert_file: " "},
          %{cert_file: "/crt", key_file: false},
          %{server_name: "bad name"},
          %{server_name: "https://router"},
          %{server_name: "a..b"},
          %{insecure: true}
        ] do
      assert {:error, [_ | _]} = validate.(tls)
    end
  end

  test "the Envoy module is off by default and needs a control socket" do
    validate = fn module -> Config.validate(%{wedges: %{ingress: %{envoy_module: module}}}) end

    off = %{
      enabled: false,
      control_socket: nil,
      fast_path: true,
      upstream_cluster_address: nil,
      upstream_cluster_port: nil
    }

    assert Config.default().wedges.ingress.envoy_module == off
    assert {:ok, _} = validate.(%{})

    assert {:ok, config} =
             Config.from_yaml("""
             wedges:
               ingress:
                 envoy_module:
                   enabled: true
                   control_socket: /run/mesh-envoy/control.sock
                   fast_path: false
                   upstream_cluster_address: router.example
                   upstream_cluster_port: 8443
             """)

    assert config.wedges.ingress.envoy_module == %{
             enabled: true,
             control_socket: "/run/mesh-envoy/control.sock",
             fast_path: false,
             upstream_cluster_address: "router.example",
             upstream_cluster_port: 8443
           }

    assert Config.validate(config) == {:ok, config}
    assert {:ok, _} = validate.(%{upstream_cluster_address: "192.0.2.1"})
    assert {:ok, _} = validate.(%{upstream_cluster_address: "2001:db8::1"})

    assert {:error, ["ingress.envoy_module.enabled requires control_socket"]} =
             validate.(%{enabled: true})

    assert {:error,
            ["ingress.envoy_module.upstream_cluster_port requires upstream_cluster_address"]} =
             validate.(%{upstream_cluster_port: 443})

    for module <- [
          %{fast_path: "false"},
          %{control_socket: ""},
          %{control_socket: " "},
          %{control_socket: "run/control.sock"},
          %{control_socket: "/run/control.sock\n"},
          %{control_socket: "/" <> String.duplicate("a", 103)},
          %{upstream_cluster_address: ""},
          %{upstream_cluster_address: "https://router"},
          %{upstream_cluster_address: "router:443"},
          %{upstream_cluster_address: "router", upstream_cluster_port: 0},
          %{upstream_cluster_address: "router", upstream_cluster_port: 65_536},
          %{enabled: "yes"},
          %{module: "x"}
        ] do
      assert {:error, [_ | _]} = validate.(module)
    end
  end

  test "opt-ins have no children by default and one independent supervisor per enabled feature" do
    sup = start_supervised!({OptInSup, name: nil})
    assert Supervisor.which_children(sup) == []

    assert {:ok, config} =
             Config.validate(%{extensions: %{acp: %{enabled: true}, room: %{enabled: true}}})

    enabled = start_supervised!({OptInSup, name: nil, config: config}, id: :enabled)
    children = Supervisor.which_children(enabled)
    assert Enum.sort(for {id, _, :supervisor, _} <- children, do: id) == [:acp, :provisioner, :room]
    {:room, room, _, _} = List.keyfind(children, :room, 0)
    {:acp, acp, _, _} = List.keyfind(children, :acp, 0)
    assert room != acp
    assert :ok = Supervisor.terminate_child(enabled, :room)
    assert Process.alive?(acp)
  end
end
