defmodule Mesh.UpstreamTls do
  @moduledoc """
  Builds the TLS client options for one HTTPS upstream connection.

  The files are read on every connect, because mounted certificates and trust
  bundles rotate on disk. A configured file that is missing or malformed is an
  error, never a fallback to weaker verification.
  """

  @max_pem_bytes 1_048_576
  @key_types [:PrivateKeyInfo, :ECPrivateKey, :RSAPrivateKey]

  @spec transport_opts(URI.t(), map() | nil) :: {:ok, keyword()} | {:error, atom()}
  def transport_opts(%URI{scheme: "https", host: host}, tls) when is_map(tls) do
    if Enum.all?(Map.values(tls), &is_nil/1) do
      # Pin TLS SNI and hostname verification to the upstream URI host even when
      # StreamProxy sets Mint's HTTP :authority to the public route hostname.
      {:ok, [server_name_indication: String.to_charlist(host)]}
    else
      with {:ok, cacerts} <- cacerts(tls[:ca_file]),
           {:ok, identity} <- identity(tls[:cert_file], tls[:key_file]) do
        {:ok,
         [
           verify: :verify_peer,
           cacerts: cacerts,
           server_name_indication: String.to_charlist(tls[:server_name] || host),
           customize_hostname_check: [
             match_fun: :public_key.pkix_verify_hostname_match_fun(:https)
           ],
           # A resumed TLS 1.2 session would skip the check against a rotated CA.
           reuse_sessions: false
         ] ++ identity}
      end
    end
  rescue
    # :public_key raises on malformed PEM, certificates and keys.
    _ -> {:error, :invalid_pem}
  end

  def transport_opts(%URI{scheme: "https", host: host}, nil) when is_binary(host),
    do: {:ok, [server_name_indication: String.to_charlist(host)]}

  def transport_opts(_, _), do: {:ok, []}

  defp cacerts(nil), do: {:ok, :public_key.cacerts_get()}

  defp cacerts(path) do
    with {:ok, entries} <- read_pem(path), do: certificates(entries)
  end

  defp identity(nil, nil), do: {:ok, []}
  defp identity(nil, _), do: {:error, :missing_certificate}

  # Without a key file, the certificate file is a combined bundle.
  defp identity(cert_file, key_file) do
    with {:ok, entries} <- read_pem(cert_file),
         {:ok, chain} <- certificates(entries),
         {:ok, key_entries} <- if(key_file, do: read_pem(key_file), else: {:ok, entries}),
         {:ok, key} <- private_key(key_entries) do
      {:ok, [certs_keys: [%{cert: chain, key: key}]]}
    end
  end

  defp certificates(entries) do
    case for {:Certificate, der, :not_encrypted} <- entries, do: der do
      [] ->
        {:error, :missing_certificate}

      ders ->
        Enum.each(ders, &:public_key.pkix_decode_cert(&1, :otp))
        {:ok, ders}
    end
  end

  defp private_key(entries) do
    case for {type, _, :not_encrypted} = entry when type in @key_types <- entries, do: entry do
      [{type, der, _} = entry] ->
        _ = :public_key.pem_entry_decode(entry)
        {:ok, {type, der}}

      _ ->
        {:error, :expected_one_private_key}
    end
  end

  defp read_pem(path) do
    case File.open(path, [:read, :binary], &IO.binread(&1, @max_pem_bytes + 1)) do
      {:ok, pem} when is_binary(pem) and byte_size(pem) <= @max_pem_bytes ->
        {:ok, :public_key.pem_decode(pem)}

      _ ->
        {:error, :unreadable_file}
    end
  end
end
