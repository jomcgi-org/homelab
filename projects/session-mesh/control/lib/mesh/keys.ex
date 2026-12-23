defmodule Mesh.Keys do
  @moduledoc """
  Node-local key rings. A rotation keeps the previous key for in-flight tokens.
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

  @impl true
  def init(opts) do
    with {:ok, reply_ring} <- init_reply_ring(opts) do
      rings =
        Map.new(@purposes, fn
          :reply_token -> {:reply_token, reply_ring}
          purpose -> {purpose, [generate(purpose)]}
        end)

      {:ok, rings}
    end
  end

  defp init_reply_ring(opts) do
    case Keyword.fetch(opts, :reply_key) do
      :error ->
        {:ok, [generate(:reply_token)]}

      {:ok, nil} ->
        {:ok, [generate(:reply_token)]}

      {:ok, {kid, key}} when is_binary(kid) and kid != "" and is_binary(key) and byte_size(key) == 32 ->
        {:ok, [{kid, key}]}

      {:ok, _} ->
        {:stop, :invalid_reply_key}
    end
  end

  # Keep private material out of crash reports and supervisor diagnostics.
  @impl true
  def format_status(status), do: %{status | state: :redacted}

  @impl true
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
