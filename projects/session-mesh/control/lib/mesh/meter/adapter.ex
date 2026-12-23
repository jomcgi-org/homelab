defmodule Mesh.Meter.Adapter do
  @moduledoc "Ledger boundary. Successful settlement acknowledges a durable cumulative watermark."

  @callback reserve(params :: map(), opts :: keyword()) :: {:ok, map()} | {:error, atom()}
  @callback settle(params :: map(), opts :: keyword()) :: {:ok, map()} | {:error, atom()}
  @callback emit_usage(events :: [map()], opts :: keyword()) :: :ok | {:error, atom()}
end
