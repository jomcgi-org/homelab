defmodule Mesh.Keys do
  @moduledoc """
  The first key signs new tokens. Remaining keys verify in-flight tokens.
  Rotate each purpose independently, with at least one token lifetime between rotations.
  """
  use GenServer

  @type purpose :: :mesh_jwt | :reply_token | :charge_token
  @purposes [:mesh_jwt, :reply_token, :charge_token]

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  @spec current_key(purpose(), GenServer.server()) :: {String.t(), binary() | JOSE.JWK.t()}
  def current_key(purpose, server \\ __MODULE__) when purpose in @purposes,
    do: GenServer.call(server, {:current, purpose})

  @spec get_key(purpose(), String.t(), GenServer.server()) ::
          {:ok, binary() | JOSE.JWK.t()} | :error
  def get_key(purpose, kid, server \\ __MODULE__) when purpose in @purposes,
    do: GenServer.call(server, {:get, purpose, kid})

  @spec rotate(purpose(), GenServer.server()) :: {:ok, String.t()}
  def rotate(purpose, server \\ __MODULE__) when purpose in @purposes,
    do: GenServer.call(server, {:rotate, purpose})

  @spec jwks(purpose(), GenServer.server()) :: map()
  def jwks(purpose, server \\ __MODULE__) when purpose in @purposes,
    do: GenServer.call(server, {:jwks, purpose})

  def mesh_jwt_key(server \\ __MODULE__), do: current_key(:mesh_jwt, server)
  def mesh_jwt_keys(server \\ __MODULE__), do: GenServer.call(server, :mesh_jwt_keys)

  @impl true
  def init(opts) do
    with {:ok, reply} <- reply_ring(opts),
         {:ok, jwt} <- jwt_ring(opts, reply),
         {:ok, charge} <- charge_ring(opts) do
      {:ok, %{reply_token: reply, mesh_jwt: jwt, charge_token: charge}}
    end
  end

  defp reply_ring(opts) do
    ring =
      cond do
        opts[:reply_keys] != nil -> opts[:reply_keys]
        opts[:reply_key] != nil -> [opts[:reply_key]]
        path = System.get_env("MESH_REPLY_KEYS_FILE") -> path |> File.read!() |> parse_file()
        value = System.get_env("MESH_REPLY_KEY") -> [parse_line(String.trim(value))]
        Node.alive?() or opts[:require_shared_reply_key] == true -> :missing
        true -> [generate(:reply_token)]
      end

    cond do
      ring == :missing -> {:stop, :missing_shared_reply_key}
      valid_ring?(ring, &seed?/1) -> {:ok, ring}
      true -> {:stop, :invalid_reply_key}
    end
  rescue
    _ -> {:stop, :invalid_reply_key}
  catch
    _, _ -> {:stop, :invalid_reply_key}
  end

  defp valid_ring?(ring, valid?) when is_list(ring) and ring != [] do
    Enum.all?(ring, fn
      {kid, key} when is_binary(kid) and byte_size(kid) in 1..255 -> valid?.(key)
      _ -> false
    end) and length(Enum.uniq_by(ring, &elem(&1, 0))) == length(ring)
  end

  defp valid_ring?(_, _), do: false
  defp seed?(seed), do: is_binary(seed) and byte_size(seed) == 32

  defp parse_file(text) do
    lines = text |> String.split(~r/\R/, trim: true) |> Enum.map(&String.trim/1)

    if Enum.all?(lines, &Regex.match?(~r/\A[\w.-]+:[A-Za-z0-9+\/=]+\z/, &1)) do
      Enum.map(lines, &parse_line/1)
    else
      case Jason.decode(text) do
        {:ok, parsed} -> parse_entries(parsed)
        _ ->
          {:ok, parsed} = YamlElixir.read_from_string(text)
          parse_entries(parsed)
      end
    end
  end

  defp parse_entries(%{"keys" => entries}), do: parse_entries(entries)
  defp parse_entries(%{"reply_keys" => entries}), do: parse_entries(entries)
  defp parse_entries(%{"kid" => _} = entry), do: parse_entries([entry])

  defp parse_entries(entries) do
    Enum.map(entries, fn
      %{"kid" => kid} = entry ->
        {kid, Base.decode64!(entry["key"] || entry["key_b64"] || entry["base64"])}

      {kid, value} -> {kid, Base.decode64!(value)}
      [kid, value] -> {kid, Base.decode64!(value)}
      line when is_binary(line) -> parse_line(line)
    end)
  end

  defp parse_line(value) do
    case String.split(value, ":", parts: 2) do
      [kid, encoded] -> {kid, Base.decode64!(encoded)}
      [encoded] ->
        seed = Base.decode64!(encoded)
        kid = :crypto.hash(:sha256, seed) |> Base.url_encode64(padding: false)
        {kid, seed}
    end
  end

  defp jwt_ring(opts, reply) do
    ring =
      cond do
        opts[:mesh_jwt_keys] != nil -> opts[:mesh_jwt_keys]
        opts[:mesh_jwt_key] != nil -> [opts[:mesh_jwt_key]]
        true ->
          for {kid, key} <- reply do
            seed = :crypto.mac(:hmac, :sha256, key, "mesh-session-jwt-ed25519-v1")
            jwt_id = :crypto.hash(:sha256, "mesh-jwt:" <> kid) |> Base.url_encode64(padding: false)
            {jwt_id, seed}
          end
      end

    if valid_ring?(ring, &(seed?(&1) or is_struct(&1, JOSE.JWK))) do
      {:ok, Enum.map(ring, fn {kid, key} -> {kid, signing_key(key)} end)}
    else
      {:stop, :invalid_mesh_jwt_key}
    end
  rescue
    _ -> {:stop, :invalid_mesh_jwt_key}
  end

  defp signing_key(%JOSE.JWK{} = key), do: key

  defp signing_key(seed) do
    {public, _} = :crypto.generate_key(:eddsa, :ed25519, seed)
    JOSE.JWK.from_map(%{
      "kty" => "OKP",
      "crv" => "Ed25519",
      "x" => Base.url_encode64(public, padding: false),
      "d" => Base.url_encode64(seed, padding: false)
    })
  end

  defp charge_ring(opts) do
    ring =
      cond do
        opts[:charge_token_keys] != nil -> opts[:charge_token_keys]
        opts[:charge_token_key] != nil -> [opts[:charge_token_key]]
        path = System.get_env("MESH_CHARGE_KEYS_FILE") -> path |> File.read!() |> parse_file()
        true -> [generate(:charge_token)]
      end

    if valid_ring?(ring, &(seed?(&1) or is_struct(&1, JOSE.JWK))) do
      {:ok, Enum.map(ring, fn {kid, key} -> {kid, signing_key(key)} end)}
    else
      {:stop, :invalid_charge_token_key}
    end
  rescue
    _ -> {:stop, :invalid_charge_token_key}
  catch
    _, _ -> {:stop, :invalid_charge_token_key}
  end

  # Keep private material out of crash reports and supervisor diagnostics.
  @impl true
  def format_status(status), do: %{status | state: :redacted}

  @impl true
  def handle_call(:mesh_jwt_keys, _from, rings), do: {:reply, rings.mesh_jwt, rings}

  def handle_call({:current, purpose}, _from, rings), do: {:reply, hd(rings[purpose]), rings}

  def handle_call({:get, purpose, kid}, _from, rings) do
    case List.keyfind(rings[purpose], kid, 0) do
      nil -> {:reply, :error, rings}
      {_, key} -> {:reply, {:ok, key}, rings}
    end
  end

  def handle_call({:rotate, purpose}, _from, rings) do
    {kid, _} = current = generate(purpose)
    {:reply, {:ok, kid}, Map.put(rings, purpose, [current, hd(rings[purpose])])}
  end

  def handle_call({:jwks, :reply_token}, _from, rings), do: {:reply, %{"keys" => []}, rings}

  def handle_call({:jwks, purpose}, _from, rings) do
    public =
      for {kid, key} <- rings[purpose] do
        {_, fields} = JOSE.JWK.to_public_map(key)
        Map.merge(fields, %{"kid" => kid, "use" => "sig", "alg" => "EdDSA"})
      end

    {:reply, %{"keys" => public}, rings}
  end

  defp generate(purpose) do
    kid = Base.url_encode64(:crypto.strong_rand_bytes(12), padding: false)

    key =
      if purpose == :reply_token,
        do: :crypto.strong_rand_bytes(32),
        else: JOSE.JWK.generate_key({:okp, :Ed25519})

    {kid, key}
  end
end
