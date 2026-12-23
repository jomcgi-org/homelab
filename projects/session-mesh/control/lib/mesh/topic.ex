defmodule Mesh.Topic do
  @moduledoc "A tenant-scoped topic with the provenance shown in peer listings."

  defstruct [:kind, :key, source: :claimed]

  @type t :: %__MODULE__{kind: String.t(), key: String.t(), source: :attested | :claimed}

  @spec new(String.t(), String.t(), :attested | :claimed) :: {:ok, t()} | {:error, :invalid_topic}
  def new(kind, key, source \\ :claimed)

  def new(kind, key, source)
      when is_binary(kind) and is_binary(key) and source in [:attested, :claimed] do
    if Enum.all?([kind, key], &(String.valid?(&1) and String.trim(&1) != "")) do
      {:ok, %__MODULE__{kind: kind, key: key, source: source}}
    else
      {:error, :invalid_topic}
    end
  end

  def new(_, _, _), do: {:error, :invalid_topic}

  @spec to_map(t()) :: map()
  def to_map(%__MODULE__{kind: kind, key: key, source: source}),
    do: %{kind: kind, key: key, source: Atom.to_string(source)}
end
