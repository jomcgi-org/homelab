defmodule Mesh.Ingress.Hostname do
  @moduledoc "Permanent sandbox names occupy exactly one label under the configured domain."

  @label ~r/\A[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\z/
  @authority ~r/\A([a-z0-9]{1,16})-([a-f0-9]{32})\.([a-z0-9.-]+)(?::([0-9]{1,5}))?\z/

  @spec mint_route_id() :: String.t()
  def mint_route_id, do: Base.encode16(:crypto.strong_rand_bytes(16), case: :lower)

  @spec format_host(String.t(), String.t(), String.t()) ::
          {:ok, String.t()} | {:error, :invalid_host}
  def format_host(shard, id, domain)
      when is_binary(shard) and is_binary(id) and is_binary(domain) do
    domain = String.downcase(domain, :ascii)
    host = shard <> "-" <> id <> "." <> domain

    if byte_size(host) <= 253 and Regex.match?(~r/\A[a-z0-9]{1,16}\z/, shard) and
         Regex.match?(~r/\A[0-9a-f]{32}\z/, id) and
         Enum.all?(String.split(domain, "."), &Regex.match?(@label, &1)),
       do: {:ok, host},
       else: {:error, :invalid_host}
  end

  def format_host(_, _, _), do: {:error, :invalid_host}

  @spec parse_host(String.t(), String.t()) ::
          {:ok,
           %{shard: String.t(), route_id: String.t(), host: String.t(), port: integer() | nil}}
          | {:error, :invalid_host}
  def parse_host(header, domain)
      when is_binary(header) and byte_size(header) <= 259 and is_binary(domain) do
    with [_, shard, id, suffix | rest] <- Regex.run(@authority, String.downcase(header, :ascii)),
         true <- suffix == String.downcase(domain, :ascii),
         {:ok, host} <- format_host(shard, id, suffix),
         port = if(rest != [], do: String.to_integer(hd(rest))),
         true <- is_nil(port) or port in 1..65_535 do
      {:ok, %{shard: shard, route_id: id, host: host, port: port}}
    else
      _ -> {:error, :invalid_host}
    end
  end

  def parse_host(_, _), do: {:error, :invalid_host}
end
