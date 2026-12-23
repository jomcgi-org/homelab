defmodule ProtocGenElixir.MixProject do
  use Mix.Project

  # Build the generator offline from the same package as the runtime.
  def project do
    [
      app: :protoc_gen_elixir,
      version: "0.1.0",
      elixir: "~> 1.18",
      deps: [{:protobuf, path: "deps/protobuf"}],
      escript: [main_module: Protobuf.Protoc.CLI, name: "protoc-gen-elixir"]
    ]
  end

  def application, do: [extra_applications: [:logger]]
end
