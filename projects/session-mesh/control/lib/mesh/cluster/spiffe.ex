defmodule Mesh.Cluster.Spiffe do
  @moduledoc "Authenticate a single SPIFFE identity after TLS validates the certificate chain."
  require Record

  for {key, name} <- [
        certificate: :OTPCertificate,
        tbs: :OTPTBSCertificate,
        extension: :Extension
      ] do
    Record.defrecordp(
      key,
      name,
      Record.extract(name, from_lib: "public_key/include/OTP-PUB-KEY.hrl")
    )
  end

  @subject_alt_name {2, 5, 29, 17}

  @spec extract_spiffe_ids(tuple()) :: [String.t()]
  def extract_spiffe_ids(certificate(tbsCertificate: tbs(extensions: extensions)))
      when is_list(extensions) do
    for extension(extnID: @subject_alt_name, extnValue: names) <- extensions,
        {:uniformResourceIdentifier, uri} <- names,
        "spiffe://" <> _ = id <- [to_string(uri)],
        do: id
  end

  def extract_spiffe_ids(_), do: []

  @spec parse_spiffe_id(String.t()) ::
          {:ok, %{trust_domain: String.t(), path: String.t()}} | {:error, :invalid_spiffe_id}
  def parse_spiffe_id("spiffe://" <> rest) when byte_size(rest) <= 2039 do
    with [domain, path] <- String.split(rest, "/", parts: 2),
         true <- Regex.match?(~r/\A[a-z0-9._-]{1,255}\z/, domain),
         true <- Enum.all?(String.split(path, "/"), &valid_segment?/1) do
      {:ok, %{trust_domain: domain, path: "/" <> path}}
    else
      _ -> {:error, :invalid_spiffe_id}
    end
  end

  def parse_spiffe_id(_), do: {:error, :invalid_spiffe_id}

  defp valid_segment?(segment),
    do: segment not in [".", ".."] and Regex.match?(~r/\A[a-zA-Z0-9._-]+\z/, segment)

  @spec verify_fun(keyword()) :: {function(), map()}
  def verify_fun(opts) do
    state = %{
      trust_domain: Keyword.fetch!(opts, :trust_domain),
      allowed_prefix: opts[:allowed_prefix],
      allowed_ids: opts[:allowed_ids]
    }

    {&__MODULE__.verify_peer/3, state}
  end

  def verify_peer(_cert, {:bad_cert, _} = reason, _state), do: {:fail, reason}
  def verify_peer(_cert, {:extension, _}, state), do: {:unknown, state}
  def verify_peer(_cert, :valid, state), do: {:valid, state}

  def verify_peer(cert, :valid_peer, state) do
    with [id] <- extract_spiffe_ids(cert),
         {:ok, %{trust_domain: domain, path: path}} <- parse_spiffe_id(id),
         true <- domain == state.trust_domain,
         true <-
           is_nil(state[:allowed_prefix]) or String.starts_with?(path, state[:allowed_prefix]),
         true <- is_nil(state[:allowed_ids]) or id in state[:allowed_ids] do
      {:valid, state}
    else
      _ -> {:fail, :invalid_spiffe_id}
    end
  end
end
