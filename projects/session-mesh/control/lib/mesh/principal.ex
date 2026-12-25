defmodule Mesh.Principal do
  @moduledoc """
  Identity returned by RuntimeService.VerifyCaller. Only the trusted adapter
  may build a principal. Never pass request parameters to from_verified/1.
  """
  alias Mesh.Topic

  defstruct [
    :tenant_id,
    :actor_id,
    :zone,
    :expires_at,
    :runtime_binding,
    groups: [],
    attested_topics: []
  ]

  @type t :: %__MODULE__{
          tenant_id: String.t(),
          actor_id: String.t(),
          zone: String.t(),
          expires_at: DateTime.t(),
          groups: [String.t()],
          attested_topics: [Topic.t()],
          runtime_binding:
            nil | %{actor_uid: String.t(), activation_id: String.t(), runtime_ref: String.t()}
        }

  @spec from_verified(map()) :: {:ok, t()} | {:error, :invalid_principal}
  def from_verified(claims) when is_map(claims) do
    tenant = field(claims, :tenant_id)
    actor = field(claims, :actor_id)
    zone = field(claims, :zone)
    groups = field(claims, :groups, [])

    with true <- Enum.all?([tenant, actor, zone], &identifier?/1),
         true <- is_list(groups) and Enum.all?(groups, &identifier?/1),
         {:ok, expiry} <- timestamp(field(claims, :expires_at)),
         {:ok, binding} <- runtime_binding(field(claims, :runtime_binding)),
         {:ok, topics} <- attested_topics(field(claims, :attested_topics, [])) do
      {:ok,
       %__MODULE__{
         tenant_id: tenant,
         actor_id: actor,
         zone: zone,
         groups: groups,
         expires_at: expiry,
         attested_topics: topics,
         runtime_binding: binding
       }}
    else
      _ -> {:error, :invalid_principal}
    end
  end

  def from_verified(_), do: {:error, :invalid_principal}

  @spec expired?(t(), DateTime.t()) :: boolean()
  def expired?(principal, now \\ DateTime.utc_now())

  def expired?(%__MODULE__{expires_at: %DateTime{} = expiry}, now),
    do: DateTime.compare(expiry, now) != :gt

  def expired?(%__MODULE__{}, _), do: true

  @spec actor_uid(t()) :: String.t()
  def actor_uid(%__MODULE__{runtime_binding: nil, actor_id: id}), do: id
  def actor_uid(%__MODULE__{runtime_binding: binding}), do: binding.actor_uid

  @spec activation_id(t()) :: String.t() | nil
  def activation_id(%__MODULE__{runtime_binding: nil}), do: nil
  def activation_id(%__MODULE__{runtime_binding: binding}), do: binding.activation_id

  defp field(map, key, default \\ nil),
    do: Map.get(map, key, Map.get(map, Atom.to_string(key), default))

  defp identifier?(value),
    do: is_binary(value) and String.valid?(value) and String.trim(value) != ""

  defp timestamp(%DateTime{} = value), do: {:ok, value}
  defp timestamp(seconds) when is_integer(seconds), do: DateTime.from_unix(seconds)

  defp timestamp(text) when is_binary(text) do
    with {:ok, dt, _} <- DateTime.from_iso8601(text), do: {:ok, dt}
  end

  defp timestamp(_), do: :error

  # OTP 27's :jose_json_otp decodes JSON null as :null rather than nil.
  defp runtime_binding(value) when value in [nil, :null], do: {:ok, nil}

  defp runtime_binding(map) when is_map(map) do
    binding = Map.new([:actor_uid, :activation_id, :runtime_ref], &{&1, field(map, &1)})
    if Enum.all?(Map.values(binding), &identifier?/1), do: {:ok, binding}, else: :error
  end

  defp runtime_binding(_), do: :error

  defp attested_topics(topics) when is_list(topics) do
    Enum.reduce_while(Enum.reverse(topics), {:ok, []}, fn entry, {:ok, acc} ->
      with true <- is_map(entry),
           {:ok, topic} <- Topic.new(field(entry, :kind), field(entry, :key), :attested) do
        {:cont, {:ok, [topic | acc]}}
      else
        _ -> {:halt, :error}
      end
    end)
  end

  defp attested_topics(_), do: :error
end
