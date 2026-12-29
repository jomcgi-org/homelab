defmodule Mesh.Config do
  @moduledoc """
  Validates deployment settings before the supervision tree starts.

  The defaults define the allowed keys. YAML strings resolve only against
  those keys and the explicit enum values below.
  """

  defstruct cluster: %{data_region: "local", net_ticktime_ms: 10_000, revocation_bound_ms: 30_000},
            wedges: %{
              coordination: %{enabled: true},
              ingress: %{
                enabled: false,
                mode: :ext_authz,
                proxy_port: 4001,
                endpoint_ttl_ms: 5_000,
                endpoint_stale_while_revalidate_ms: 0,
                caller_cache_ttl_ms: 0,
                oidc_authorize_url: nil,
                oidc_token_url: nil,
                oidc_jwks_url: nil,
                oidc_issuer: nil,
                oidc_client_id: nil,
                oidc_client_secret_env: nil,
                sandbox_domain: "mesh.localhost",
                interstitial_enabled: true,
                auth_host: "auth.localhost",
                launch_zones: [],
                route_id_format: :hex,
                named_routes: %{enabled: false, claim_zones: [], reserved_aliases: []},
                # The zone of a caller, and the zones where it may start apps.
                app_routes: %{enabled: false, managed_zones: %{}},
                mesh_issuer: "mesh",
                local_dev_only: false,
                lease_ttl_ms: 20_000,
                upstream_target_header: nil,
                upstream_tls: %{ca_file: nil, cert_file: nil, key_file: nil, server_name: nil},
                # Envoy carries the streams itself, and Mesh.Ingress.EnvoyControl controls it.
                envoy_module: %{
                  enabled: false,
                  control_socket: nil,
                  # The module decides warm requests itself. Without it, Envoy
                  # asks ext_authz for each request.
                  fast_path: true,
                  upstream_cluster_address: nil,
                  upstream_cluster_port: nil
                }
              }
            },
            extensions: %{
              rate_lease: %{
                enabled: false,
                refresh_ms: 5_000,
                ttl_ms: 20_000,
                req_per_sec: 1000,
                wake_per_sec: 64
              },
              acp: %{enabled: false},
              room: %{enabled: false},
              service_pool: %{enabled: false},
              meter: %{
                enabled: false,
                bucket_pct: 10,
                outage_fallback_units: 0,
                charge_token_mint_zones: [],
                charge_handle_admit_zones: []
              }
            },
            adapters: %{
              runtime: %{transport: :stub, endpoint: nil},
              provisioner: %{transport: :grpc, endpoint: nil},
              meter: %{transport: :grpc, endpoint: nil},
              mailbox_store: %{backend: :memory, data_dir: nil, dsn: nil, dsn_env: nil},
              route_store: %{backend: :runtime_derived, data_dir: nil, dsn: nil, dsn_env: nil}
            },
            wake_zones: %{},
            limits: %{
              http_attachment_lease_ms: 10_000,
              max_payload_bytes: 65_536,
              mailbox_max_msgs: 256,
              mailbox_max_bytes: 1_048_576,
              # Blocked requests wait inside Envoy's 20 s ext_authz timeout.
              wake_timeout_ms: 15_000,
              # Browser wakes and launches wait for a new worker in the background.
              cold_wake_timeout_ms: 90_000,
              wake_bulkhead_max: 64,
              wake_failure_budget: 3,
              wake_retry_base_ms: 1_000,
              wake_retry_max_ms: 60_000,
              wake_failure_cooldown_ms: 3_600_000,
              empty_wake_cooldown_ms: 3_600_000,
              wake_attach_timeout_ms: 150_000,
              wake_suspend_grace_ms: 5_000,
              followup_hop_ttl_ms: 900_000,
              wakes_per_hour: 6,
              max_message_hops: 4,
              wake_breaker_threshold: 5,
              wake_breaker_cooldown_ms: 10_000,
              max_sessions: 1_000
            },
            audit: %{fail_closed_actions: [:policy_reload, :explain, :admin]},
            http: %{enabled: true, port: 4000, ip: {127, 0, 0, 1}}

  # Headers that carry HTTP framing, credentials or the mesh's own claims.
  @reserved_headers ~w(host connection keep-alive te trailer transfer-encoding upgrade expect
                       authorization cookie set-cookie forwarded via traceparent tracestate baggage)
  @reserved_header_prefixes ~w(content- proxy- sec- x-forwarded- x-mesh-)

  @type t :: %__MODULE__{}

  @spec default() :: t()
  def default, do: %__MODULE__{}

  @spec load_yaml(Path.t()) :: {:ok, t()} | {:error, term()}
  def load_yaml(path) do
    with {:ok, settings} <- YamlElixir.read_from_file(path), do: validate(settings)
  end

  @spec from_yaml(String.t()) :: {:ok, t()} | {:error, term()}
  def from_yaml(yaml) do
    with {:ok, settings} <- YamlElixir.read_from_string(yaml), do: validate(settings)
  end

  @spec validate(map()) :: {:ok, t()} | {:error, [String.t()]}
  def validate(%__MODULE__{} = settings), do: validate(Map.from_struct(settings))

  def validate(settings) when is_map(settings) do
    {values, errors} = section(settings, Map.from_struct(default()), "")
    lease = values.extensions.rate_lease
    cluster = values.cluster
    ingress = values.wedges.ingress
    limits = values.limits

    errors =
      for {valid, message} <- [
            {valid_oidc?(ingress), "incomplete or insecure ingress OIDC configuration"},
            {not ingress.enabled or ingress.local_dev_only or external_host?(ingress.auth_host),
             "ingress.auth_host must be a non-local DNS name"},
            {ingress.lease_ttl_ms < cluster.revocation_bound_ms,
             "ingress.lease_ttl_ms must be below revocation_bound_ms"},
            {ingress.caller_cache_ttl_ms == 0 or
               ingress.caller_cache_ttl_ms + ingress.lease_ttl_ms < cluster.revocation_bound_ms,
             "ingress.caller_cache_ttl_ms + ingress.lease_ttl_ms must be below revocation_bound_ms"},
            {ingress.endpoint_stale_while_revalidate_ms == 0 or ingress.endpoint_ttl_ms > 0,
             "ingress.endpoint_stale_while_revalidate_ms requires positive endpoint_ttl_ms"},
            {ingress.endpoint_stale_while_revalidate_ms == 0 or
               ingress.endpoint_ttl_ms + ingress.endpoint_stale_while_revalidate_ms + 1_000 <=
                 cluster.revocation_bound_ms,
             "ingress.endpoint_ttl_ms + ingress.endpoint_stale_while_revalidate_ms must leave room below revocation_bound_ms"},
            {ingress.named_routes.enabled or
               (ingress.named_routes.claim_zones == [] and
                  ingress.named_routes.reserved_aliases == []),
             "ingress.named_routes.claim_zones and reserved_aliases require named_routes.enabled"},
            {ingress.app_routes.enabled or ingress.app_routes.managed_zones == %{},
             "ingress.app_routes.managed_zones requires app_routes.enabled"},
            # A hex route has no audience of its own.
            {not ingress.app_routes.enabled or ingress.route_id_format == :words,
             "ingress.app_routes.enabled requires route_id_format words"},
            {not ingress.local_dev_only or
               String.ends_with?(ingress.sandbox_domain, ".localhost"),
             "local_dev_only requires a .localhost sandbox domain"},
            {is_nil(ingress.upstream_tls.key_file) or is_binary(ingress.upstream_tls.cert_file),
             "ingress.upstream_tls.key_file requires cert_file"},
            {not ingress.envoy_module.enabled or is_binary(ingress.envoy_module.control_socket),
             "ingress.envoy_module.enabled requires control_socket"},
            {is_nil(ingress.envoy_module.upstream_cluster_port) or
               is_binary(ingress.envoy_module.upstream_cluster_address),
             "ingress.envoy_module.upstream_cluster_port requires upstream_cluster_address"},
            {lease.refresh_ms < lease.ttl_ms, "rate_lease.refresh_ms must be below ttl_ms"},
            {cluster.net_ticktime_ms < lease.ttl_ms, "net_ticktime_ms must be below ttl_ms"},
            {limits.cold_wake_timeout_ms >= limits.wake_timeout_ms,
             "limits.cold_wake_timeout_ms must not be below wake_timeout_ms"},
            {lease.ttl_ms < cluster.revocation_bound_ms,
             "ttl_ms must be below revocation_bound_ms"}
          ],
          not valid,
          reduce: errors do
        errors -> [message | errors]
      end

    if errors == [], do: {:ok, struct!(__MODULE__, values)}, else: {:error, Enum.sort(errors)}
  end

  def validate(_), do: {:error, ["expected a configuration map"]}

  defp valid_oidc?(ingress) do
    urls = [
      ingress.oidc_authorize_url,
      ingress.oidc_token_url,
      ingress.oidc_jwks_url,
      ingress.oidc_issuer
    ]

    fields = [ingress.oidc_client_id, ingress.oidc_client_secret_env | urls]

    Enum.all?(fields, &is_nil/1) or
      (Enum.all?(fields, &is_binary/1) and
         Regex.match?(~r/\A[A-Za-z_][A-Za-z0-9_]*\z/, ingress.oidc_client_secret_env) and
         Enum.all?(urls, fn url ->
           uri = URI.parse(url)
           Mesh.RouteSync.http_url?(url) and
             (uri.scheme == "https" or
                (ingress.local_dev_only and uri.host in ["127.0.0.1", "::1", "localhost"]))
         end))
  end

  defp external_host?(host) do
    host = String.downcase(host, :ascii)

    String.contains?(host, ".") and not String.ends_with?(host, [".localhost", ".local"]) and
      Regex.match?(~r/[a-z]/, List.last(String.split(host, ".")))
  end

  def wake_limits(config, zone) do
    defaults = %{parked_ttl_s: 86_400, grace_ms: 120_000, wakes_per_hour: config.limits.wakes_per_hour}
    Map.merge(defaults, Map.get(config.wake_zones, zone, %{}))
  end

  defp wake_zones(zones, result, errors) do
    Enum.reduce(zones, {result, errors}, fn {zone, limits}, {acc, errors} ->
      if is_binary(zone) and zone != "" and is_map(limits) do
        defaults = wake_limits(default(), zone)
        {validated, more} = section(limits, defaults, "wake_zones.#{zone}.")
        supplied = Map.filter(validated, fn {key, _} ->
          Map.has_key?(limits, key) or Map.has_key?(limits, Atom.to_string(key))
        end)
        {put_in(acc.wake_zones[zone], supplied), more ++ errors}
      else
        {acc, ["invalid wake zone" | errors]}
      end
    end)
  end

  defp section(input, defaults, prefix) do
    keys = Map.keys(defaults)
    allowed = keys ++ Enum.map(keys, &Atom.to_string/1)

    errors =
      for key <- Map.keys(input), key not in allowed, do: "unknown key #{prefix}#{inspect(key)}"

    Enum.reduce(defaults, {defaults, errors}, fn {key, fallback}, {result, errors} ->
      name = Atom.to_string(key)
      path = prefix <> name
      value = Map.get(input, key, Map.get(input, name, fallback))

      cond do
        Map.has_key?(input, key) and Map.has_key?(input, name) ->
          {result, ["duplicate key #{path}" | errors]}

        path == "wake_zones" and is_map(value) ->
          wake_zones(value, result, errors)

        # Its keys are zones, not settings.
        is_map(fallback) and is_map(value) and path != "wedges.ingress.app_routes.managed_zones" ->
          {nested, more} = section(value, fallback, path <> ".")
          {Map.put(result, key, nested), more ++ errors}

        true ->
          case field(path, value, fallback) do
            {:ok, validated} -> {Map.put(result, key, validated), errors}
            :error -> {result, ["invalid value for #{path}" | errors]}
          end
      end
    end)
  end

  defp field("wake_zones." <> _ = key, value, _) do
    cond do
      String.ends_with?(key, ".grace_ms") -> check(value, value in 0..120_000)
      String.ends_with?(key, ".parked_ttl_s") -> check(value, value in 1..4_294_967)
      true -> check(value, is_integer(value) and value > 0)
    end
  end

  defp field("wedges.ingress.mode", value, _), do: enum(value, [:ext_authz])
  defp field("wedges.ingress.route_id_format", value, _), do: enum(value, [:hex, :words])

  defp field("wedges.ingress.upstream_target_header", "", _), do: {:ok, nil}

  defp field("wedges.ingress.upstream_target_header", value, _) when is_binary(value) do
    name = String.downcase(value, :ascii)

    valid =
      Regex.match?(~r/\A[a-z0-9][a-z0-9-]{0,63}\z/, name) and name not in @reserved_headers and
        not String.starts_with?(name, @reserved_header_prefixes)

    check(name, valid)
  end

  defp field(path, value, _)
       when path in [
              "wedges.ingress.sandbox_domain",
              "wedges.ingress.auth_host",
              "wedges.ingress.upstream_tls.server_name"
            ] and is_binary(value),
       do: check(value, host?(value))

  # The kernel takes 107 bytes, and the control plane adds a suffix of 4 bytes
  # while it prepares the socket.
  defp field("wedges.ingress.envoy_module.control_socket", value, _) when is_binary(value) do
    check(value, byte_size(value) <= 103 and Regex.match?(~r{\A(?:/[A-Za-z0-9_.-]+)+\z}, value))
  end

  defp field("wedges.ingress.envoy_module.upstream_cluster_address", value, _)
       when is_binary(value) do
    ip = match?({:ok, _}, :inet.parse_strict_address(:binary.bin_to_list(value)))
    check(value, ip or host?(value))
  end

  defp field("wedges.ingress.envoy_module.upstream_cluster_port", value, _),
    do: check(value, is_nil(value) or value in 1..65_535)

  defp field("adapters.mailbox_store.backend", value, _),
    do: enum(value, [:memory, :disk, :postgres, :jetstream])

  defp field("adapters.route_store.backend", value, _),
    do: enum(value, [:runtime_derived, :disk, :postgres])

  defp field("extensions.meter.bucket_pct", value, _), do: check(value, value in 1..25)

  defp field("extensions.meter.outage_fallback_units", value, _),
    do: check(value, is_integer(value) and value >= 0)

  defp field("extensions.meter." <> key, zones, _)
       when key in ["charge_token_mint_zones", "charge_handle_admit_zones"] do
    valid =
      is_list(zones) and Enum.uniq(zones) == zones and
        Enum.all?(zones, &(is_binary(&1) and Regex.match?(~r/\A[A-Za-z0-9_.-]{1,128}\z/, &1)))

    check(zones, valid)
  end

  defp field(path, zones, _)
       when path in ["wedges.ingress.launch_zones", "wedges.ingress.named_routes.claim_zones"],
       do: check(zones, zones?(zones))

  # A service must never manage the zone of the people who operate the mesh.
  defp field("wedges.ingress.app_routes.managed_zones", zones, _) do
    valid =
      is_map(zones) and
        Enum.all?(zones, fn {caller, targets} ->
          zone?(caller) and zones?(targets) and targets != [] and "human_operator" not in targets
        end)

    check(zones, valid)
  end

  defp field("wedges.ingress.named_routes.reserved_aliases", labels, _) do
    valid =
      is_list(labels) and Enum.uniq(labels) == labels and
        Enum.all?(labels, fn label ->
          is_binary(label) and
            Regex.match?(~r/\A[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\z/, label)
        end)

    check(labels, valid)
  end

  defp field("wedges.ingress.endpoint_ttl_ms", value, _),
    do: check(value, is_integer(value) and value >= 0)

  defp field("wedges.ingress.endpoint_stale_while_revalidate_ms", value, _),
    do: check(value, is_integer(value) and value >= 0)

  defp field("wedges.ingress.caller_cache_ttl_ms", value, _),
    do: check(value, is_integer(value) and value >= 0)

  defp field("wedges.ingress.proxy_port", value, _),
    do: check(value, is_nil(value) or value in 1..65_535)

  defp field("http.port", value, _), do: check(value, value in 1..65_535)

  defp field("http.ip", value, _) when is_binary(value) do
    case :inet.parse_strict_address(:binary.bin_to_list(value)) do
      {:ok, ip} -> {:ok, ip}
      _ -> :error
    end
  end

  defp field("http.ip", value, _), do: check(value, :inet.is_ip_address(value))

  defp field("audit.fail_closed_actions", values, actions) when is_list(values) do
    normalized = Enum.map(values, &enum(&1, actions))
    required = Enum.map(actions, &{:ok, &1})
    check(actions, Enum.sort(normalized) == Enum.sort(required))
  end

  defp field(_, value, transport) when transport in [:grpc, :stub],
    do: enum(value, [:grpc, :stub])

  defp field(_, nil, nil), do: {:ok, nil}

  defp field(_, value, default) when is_nil(default) or is_binary(default),
    do: check(value, is_binary(value) and String.valid?(value) and String.trim(value) != "")

  defp field(_, value, default) when is_boolean(default), do: check(value, is_boolean(value))

  defp field(_, value, default) when is_integer(default),
    do: check(value, is_integer(value) and value > 0)

  defp field(_, _, _), do: :error

  defp zones?(zones),
    do: is_list(zones) and Enum.uniq(zones) == zones and Enum.all?(zones, &zone?/1)

  # Mesh.Audit keeps the same characters, so an event always names its zone.
  defp zone?(zone), do: is_binary(zone) and Regex.match?(~r/\A[A-Za-z0-9_.-]{1,64}\z/, zone)

  defp host?(value) do
    byte_size(value) <= 253 and
      Enum.all?(String.split(value, "."), fn label ->
        byte_size(label) in 1..63 and
          Regex.match?(~r/\A[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?\z/, label)
      end)
  end

  defp enum(value, choices) do
    case Enum.find(choices, &(value == &1 or value == Atom.to_string(&1))) do
      nil -> :error
      choice -> {:ok, choice}
    end
  end

  defp check(value, true), do: {:ok, value}
  defp check(_, false), do: :error
end
