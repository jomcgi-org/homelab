defmodule Mesh.Ingress.Hostname do
  @moduledoc """
  Sandbox names occupy exactly one label under the configured domain.

  An ephemeral name belongs to one route forever: `<shard>-<32 hex digits>`, or
  `<shard>-<word>-<word>` with the opt-in word format. The opt-in named routes
  add an alias that a caller chose. The default functions accept only the hex
  form.
  """
  alias Mesh.Ingress.Words

  @label ~r/\A[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\z/
  @authority ~r/\A([a-z0-9]{1,16})-([a-f0-9]{32})\.([a-z0-9.-]+)(?::([0-9]{1,5}))?\z/
  @label_authority ~r/\A([a-z0-9-]{1,63})\.([a-z0-9.-]+)(?::([0-9]{1,5}))?\z/
  @shard ~r/\A[a-z0-9]{1,16}\z/
  @hex_id ~r/\A[a-f0-9]{32}\z/
  @hex_label ~r/\A[a-z0-9]{1,16}-[a-f0-9]{32}\z/
  @word_label ~r/\A([a-z0-9]{1,16})-([a-z]{3,16}(?:-[a-z]{3,16}){1,2})\z/
  @attempts 16

  @reserved ~w(www auth mesh api admin mail smtp imap pop ns1 ns2 dns localhost default
               internal status health metrics login oauth callback well-known static assets
               cdn docs help support billing accounts account app apps root system edge
               gateway proxy router control ingress egress broker meter provisioner)

  @spec mint_route_id() :: String.t()
  def mint_route_id, do: Base.encode16(:crypto.strong_rand_bytes(16), case: :lower)

  @doc """
  Mint an ID in the given format. The word format needs `:shard`, and skips the
  IDs that `:taken?` or `:reserved_aliases` refuse. It tries two words, then
  three, and then returns a hex ID, so it always ends.
  """
  @spec mint_route_id(:hex | :words, keyword()) :: String.t()
  def mint_route_id(format, opts \\ [])
  def mint_route_id(:hex, _), do: mint_route_id()

  def mint_route_id(:words, opts) do
    shard = opts[:shard] || "a"
    taken? = opts[:taken?] || fn _ -> false end
    reserved = opts[:reserved_aliases] || []

    unless is_binary(shard) and Regex.match?(@shard, shard),
      do: raise(ArgumentError, "invalid shard")

    free = fn words ->
      Enum.find_value(1..@attempts, fn _ ->
        id = Enum.join([shard | words.()], "-")
        if id not in reserved and not taken?.(id), do: id
      end)
    end

    free.(&Words.pair/0) || free.(&Words.triple/0) || mint_route_id()
  end

  @doc "Whether the ID is a word ID of this shard. The ID of a word route includes the shard."
  @spec word_route_id?(term(), term()) :: boolean()
  def word_route_id?(id, shard) when is_binary(id) and is_binary(shard) do
    byte_size(id) <= 63 and match?([_, ^shard, _], Regex.run(@word_label, id))
  end

  def word_route_id?(_, _), do: false

  @doc "Whether the ID has the default form, 32 lowercase hex digits."
  @spec hex_route_id?(term()) :: boolean()
  def hex_route_id?(id), do: is_binary(id) and Regex.match?(@hex_id, id)

  @doc """
  Whether a caller may choose this label. An alias never has the form of a hex
  route, neither as a host label nor as a bare route ID, so it cannot shadow one.
  """
  @spec valid_alias?(term(), [String.t()]) :: boolean()
  def valid_alias?(name, reserved \\ [])

  def valid_alias?(name, reserved) when is_binary(name) do
    Regex.match?(@label, name) and not Regex.match?(@hex_label, name) and
      not hex_route_id?(name) and name not in @reserved and name not in reserved
  end

  def valid_alias?(_, _), do: false

  @doc """
  The aliases that this ingress configuration reserves: the configured list and
  the labels of the auth host, if that host is below the sandbox domain.
  """
  @spec reserved_aliases(map()) :: [String.t()]
  def reserved_aliases(ingress) do
    configured = Map.get(named_routes(ingress), :reserved_aliases, [])
    host = String.downcase(ingress[:auth_host] || "", :ascii)
    suffix = "." <> String.downcase(ingress[:sandbox_domain] || "", :ascii)

    if suffix != "." and String.ends_with?(host, suffix) do
      labels = host |> String.replace_suffix(suffix, "") |> String.split(".")
      Enum.uniq(configured ++ labels)
    else
      configured
    end
  end

  @doc "The options of `format_host/4` and `parse_host/3` for this configuration."
  @spec hostname_opts(keyword()) :: keyword()
  def hostname_opts(opts) do
    ingress = if opts[:config], do: opts[:config].wedges.ingress, else: %{}
    words = Map.get(ingress, :route_id_format, :hex) == :words

    [
      allow_words: Keyword.get(opts, :allow_words, words),
      allow_named: Keyword.get(opts, :allow_named, Map.get(named_routes(ingress), :enabled, false))
    ]
  end

  defp named_routes(ingress), do: Map.get(ingress, :named_routes, %{})

  @spec format_host(String.t(), String.t(), String.t()) ::
          {:ok, String.t()} | {:error, :invalid_host}
  def format_host(shard, id, domain)
      when is_binary(shard) and is_binary(id) and is_binary(domain) do
    if Regex.match?(@shard, shard) and hex_route_id?(id),
      do: join(shard <> "-" <> id, domain),
      else: {:error, :invalid_host}
  end

  def format_host(_, _, _), do: {:error, :invalid_host}

  @doc """
  Format the host of any route kind. `route_id_format: :words` or `:allow_words`
  accepts a word ID, and `route_kind: :named` with `:named_routes` an alias.
  Both refuse a label of `:reserved_aliases`.
  """
  @spec format_host(String.t() | nil, String.t(), String.t(), keyword()) ::
          {:ok, String.t()} | {:error, :invalid_host}
  def format_host(shard, id, domain, opts) do
    words = opts[:allow_words] == true or opts[:route_id_format] == :words

    cond do
      opts[:route_kind] == :named ->
        if opts[:named_routes] == true,
          do: format_named_host(id, domain, opts),
          else: {:error, :invalid_host}

      words and is_binary(domain) and word_route_id?(id, shard) ->
        # A word route has one label too, so it can collide with a reserved one.
        if id in @reserved or id in (opts[:reserved_aliases] || []),
          do: {:error, :invalid_host},
          else: join(id, domain)

      true ->
        format_host(shard, id, domain)
    end
  end

  @spec format_named_host(String.t(), String.t(), keyword()) ::
          {:ok, String.t()} | {:error, :invalid_host}
  def format_named_host(name, domain, opts \\ []) do
    if is_binary(domain) and valid_alias?(name, opts[:reserved_aliases] || []),
      do: join(name, domain),
      else: {:error, :invalid_host}
  end

  defp join(label, domain) do
    domain = String.downcase(domain, :ascii)
    host = label <> "." <> domain

    if byte_size(host) <= 253 and
         Enum.all?(String.split(domain, "."), &Regex.match?(@label, &1)),
       do: {:ok, host},
       else: {:error, :invalid_host}
  end

  @spec parse_host(String.t(), String.t()) ::
          {:ok,
           %{shard: String.t(), route_id: String.t(), host: String.t(), port: integer() | nil}}
          | {:error, :invalid_host}
  def parse_host(header, domain)
      when is_binary(header) and byte_size(header) <= 259 and is_binary(domain) do
    with [_, shard, id, suffix | rest] <- Regex.run(@authority, String.downcase(header, :ascii)),
         true <- suffix == String.downcase(domain, :ascii),
         {:ok, host} <- format_host(shard, id, suffix),
         {:ok, port} <- port(rest) do
      {:ok, %{shard: shard, route_id: id, host: host, port: port}}
    else
      _ -> {:error, :invalid_host}
    end
  end

  def parse_host(_, _), do: {:error, :invalid_host}

  @doc """
  Parse an authority with the opt-in forms. `:allow_named` accepts any single
  label. Its form does not tell an alias from a word ID, so the result has the
  kind `:label` and no shard, and the route table decides. `:allow_words` alone
  accepts only word IDs.
  """
  @spec parse_host(String.t(), String.t(), keyword()) ::
          {:ok,
           %{
             required(:shard) => String.t() | nil,
             required(:route_id) => String.t(),
             required(:host) => String.t(),
             required(:port) => integer() | nil,
             optional(:kind) => :ephemeral | :label | :word
           }}
          | {:error, :invalid_host}
  def parse_host(header, domain, []), do: parse_host(header, domain)

  def parse_host(header, domain, opts) do
    case parse_host(header, domain) do
      {:ok, host} -> {:ok, Map.put(host, :kind, :ephemeral)}
      error -> if opts[:allow_named] || opts[:allow_words], do: parse_label(header, domain, opts), else: error
    end
  end

  defp parse_label(header, domain, opts)
       when is_binary(header) and byte_size(header) <= 259 and is_binary(domain) do
    with [_, label, suffix | rest] <-
           Regex.run(@label_authority, String.downcase(header, :ascii)),
         true <- suffix == String.downcase(domain, :ascii),
         true <- Regex.match?(@label, label),
         {:ok, shard, kind} <- label_kind(label, opts),
         {:ok, host} <- join(label, suffix),
         {:ok, port} <- port(rest) do
      {:ok, %{shard: shard, route_id: label, host: host, port: port, kind: kind}}
    else
      _ -> {:error, :invalid_host}
    end
  end

  defp parse_label(_, _, _), do: {:error, :invalid_host}

  defp label_kind(label, opts) do
    if opts[:allow_named] do
      {:ok, nil, :label}
    else
      with [_, shard, _] <- Regex.run(@word_label, label), do: {:ok, shard, :word}
    end
  end

  defp port([]), do: {:ok, nil}

  defp port([digits]) do
    port = String.to_integer(digits)
    if port in 1..65_535, do: {:ok, port}, else: :error
  end
end
