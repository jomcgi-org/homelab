defmodule Mesh.Cluster.DistTls do
  @moduledoc """
  Build the distribution optfile before starting a release. After rotating the
  mounted PEM files, call reload_tls_certs/0 on each node for new handshakes.
  """
  alias Mesh.Cluster.Spiffe

  @spec ssl_dist_opts(keyword()) :: {:ok, keyword()} | {:error, [String.t()]}
  def ssl_dist_opts(opts) do
    files = [
      certfile: [:Certificate],
      keyfile: [:PrivateKeyInfo, :ECPrivateKey, :RSAPrivateKey],
      cacertfile: [:Certificate]
    ]

    errors =
      for {key, types} <- files,
          not pem_file?(opts[key], types),
          do: "#{key} must point to a PEM file"

    errors =
      for {key, value, pattern} <- [
            {:trust_domain, opts[:trust_domain], ~r/\A[a-z0-9._-]{1,255}\z/},
            {:data_region, opts[:data_region], ~r/\A[a-zA-Z0-9._-]+\z/}
          ],
          not (is_binary(value) and value not in [".", ".."] and Regex.match?(pattern, value)),
          reduce: errors do
        errors -> ["invalid #{key}" | errors]
      end

    if errors == [] do
      verify =
        Spiffe.verify_fun(
          trust_domain: opts[:trust_domain],
          allowed_prefix: "/region/#{opts[:data_region]}/",
          allowed_ids: opts[:allowed_ids]
        )

      {:ok,
       [
         certfile: String.to_charlist(opts[:certfile]),
         keyfile: String.to_charlist(opts[:keyfile]),
         cacertfile: String.to_charlist(opts[:cacertfile]),
         verify: :verify_peer,
         fail_if_no_peer_cert: true,
         versions: [:"tlsv1.3", :"tlsv1.2"],
         reuse_sessions: false,
         verify_fun: verify
       ]}
    else
      {:error, Enum.reverse(errors)}
    end
  end

  defp pem_file?(path, types) do
    with true <- is_binary(path) and File.regular?(path),
         {:ok, pem} <- File.read(path) do
      Enum.any?(:public_key.pem_decode(pem), fn {type, _, _} -> type in types end)
    else
      _ -> false
    end
  rescue
    ArgumentError -> false
  end

  @spec write_optfile(Path.t(), keyword()) :: :ok | {:error, term()}
  def write_optfile(path, opts) do
    # Authenticate the URI SAN instead of the DNS name. Only servers can
    # require a client certificate with fail_if_no_peer_cert.
    client =
      opts
      |> Keyword.delete(:fail_if_no_peer_cert)
      |> Keyword.put(:server_name_indication, :disable)

    File.write(path, :io_lib.format(~c"~p.~n", [[server: opts, client: client]]))
  end

  @doc "Bind epmd to loopback by default. Use the node's private address across hosts."
  @spec release_env(Mesh.Config.t(), keyword()) :: %{String.t() => String.t()}
  def release_env(config, tls_opts \\ []) do
    cluster = config.cluster
    tick = cluster.net_ticktime_ms
    lease = config.extensions.rate_lease.ttl_ms
    port = Keyword.get(tls_opts, :epmd_port, 4370)
    address = Keyword.get(tls_opts, :epmd_address, "127.0.0.1")
    path = Keyword.get(tls_opts, :ssl_dist_optfile, "/run/mesh/ssl_dist.conf")

    with :ok <- validate_timing(tick, lease, cluster.revocation_bound_ms),
         true <- tick >= 1_000 and port in 1..65_535 and private_address?(address),
         true <- is_binary(path) and Regex.match?(~r/\A[a-zA-Z0-9_.\/-]+\z/, path) do
      %{
        "ERL_CRASH_DUMP_BYTES" => "0",
        "ERL_EPMD_PORT" => Integer.to_string(port),
        "ERL_EPMD_ADDRESS" => address,
        "ERL_FLAGS" =>
          "-proto_dist inet_tls -ssl_dist_optfile #{path} -epmd_port #{port} " <>
            "-kernel net_ticktime #{div(tick, 1_000)}"
      }
    else
      {:error, reason} ->
        raise ArgumentError, reason

      false ->
        raise ArgumentError,
              "invalid tick time, private epmd address, port or distribution optfile"
    end
  end

  defp private_address?(address) when is_binary(address) do
    case :inet.parse_strict_address(:binary.bin_to_list(address)) do
      {:ok, {127, _, _, _}} -> true
      {:ok, {10, _, _, _}} -> true
      {:ok, {172, second, _, _}} when second in 16..31 -> true
      {:ok, {192, 168, _, _}} -> true
      {:ok, {0, 0, 0, 0, 0, 0, 0, 1}} -> true
      {:ok, {first, _, _, _, _, _, _, _}} when first in 0xFC00..0xFDFF -> true
      _ -> false
    end
  end

  defp private_address?(_), do: false

  @spec reload_tls_certs() :: :ok
  def reload_tls_certs do
    :ok = :ssl.clear_pem_cache()

    # OTP 27's public API only clears the regular TLS cache. Its distribution
    # supervisor runs a second cache with the same synchronous clear request.
    if cache = Process.whereis(:ssl_pem_cache_dist) do
      :ok = GenServer.call(cache, {:unconditionally_clear_pem_cache, self()})
    end

    :ok
  end

  @spec validate_timing(integer(), integer(), integer()) :: :ok | {:error, String.t()}
  def validate_timing(tick, lease, bound)
      when is_integer(tick) and is_integer(lease) and is_integer(bound) and
             0 < tick and tick < lease and lease < bound,
      do: :ok

  def validate_timing(_, _, _),
    do: {:error, "require 0 < net_ticktime_ms < lease_ttl_ms < revocation_bound_ms"}
end
