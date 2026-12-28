defmodule Mesh.MixProject do
  use Mix.Project

  def project do
    [
      app: :session_mesh,
      version: "0.1.0",
      elixir: "~> 1.18",
      start_permanent: Mix.env() == :prod,
      deps: deps(),
      escript: [main_module: Mesh.CLI.Escript, name: "mesh", app: nil],
      releases: [session_mesh: [include_executables_for: [:unix], include_erts: false]],
      elixirc_paths: ["lib", generated()],
      test_ignore_filters: [&String.starts_with?(&1, "test/support/")],
      aliases: [compile: [&generate/1, "compile"]]
    ]
  end

  def application, do: [extra_applications: [:logger, :crypto, :public_key, :ssl], mod: {Mesh.Application, []}]

  # The offline build stages both the complete dependency graph and generated
  # sources. A standalone checkout uses Hex and the system protoc instead.
  defp deps do
    if System.get_env("HEX_OFFLINE") == "1" do
      for name <- ~w(bandit plug plug_crypto mime hpax thousand_island websock telemetry
                     jason protobuf grpc grpc_core googleapis mint finch nimble_options
                     nimble_pool jose yaml_elixir yamerl)a do
        {name, path: "deps/#{name}", override: true}
      end
    else
      [
        {:bandit, "~> 1.12"},
        {:plug, "~> 1.20"},
        {:jason, "~> 1.4"},
        {:protobuf, "~> 0.17.0"},
        {:grpc, "~> 1.0.3"},
        {:mint, "~> 1.9"},
        {:finch, "~> 0.23.0"},
        {:jose, "~> 1.11"},
        {:yaml_elixir, "~> 2.13"}
      ]
    end
  end

  defp generated, do: "_build/#{Mix.env()}/mesh_proto"

  defp generate(_) do
    unless System.get_env("HEX_OFFLINE") == "1" do
      Mix.Task.run("loadpaths")
      sources = Path.wildcard("../proto/mesh/v1/*.proto")
      output = generated()
      targets = Path.wildcard(Path.join(output, "**/*.pb.ex"))

      if length(targets) != length(sources) or Mix.Utils.stale?(sources ++ ["mix.exs"], targets) do
        File.mkdir_p!(output)
        plugin = Path.join(output, "protoc-gen-elixir")

        File.write!(plugin, """
        #!/bin/sh
        exec elixir -pa "$PROTOBUF_EBIN" -e 'Application.load(:protobuf); Protobuf.Protoc.CLI.main([])'
        """)

        File.chmod!(plugin, 0o755)

        args = [
          "-I../proto",
          "--plugin=protoc-gen-elixir=#{plugin}",
          "--elixir_out=plugins=grpc:#{output}" | sources
        ]

        env = [{"PROTOBUF_EBIN", Path.join(Mix.Project.build_path(), "lib/protobuf/ebin")}]

        case System.cmd("protoc", args, env: env, stderr_to_stdout: true) do
          {_, 0} -> :ok
          {error, _} -> Mix.raise(error)
        end
      end
    end
  end
end
