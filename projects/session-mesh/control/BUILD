filegroup(
    name = "srcs",
    srcs = glob([
        "config/**",
        "lib/**",
        "test/**",
        "mix.exs",
    ]),
    visibility = ["//visibility:public"],
)

exports_files(["mix.exs"])

genrule(
    name = "mix_test",
    srcs = [
        ":srcs",
        "mix.exs",
        "//bazel/erlang:hex_tarballs",
        "//projects/session-mesh/adapters/kubernetes:kubernetes-adapter",
        "//projects/session-mesh/adapters/meter:meter-adapter",
        "//projects/session-mesh/adapters/substrate:substrate-adapter",
        "//projects/session-mesh/proto/mesh/v1:elixir_srcs",
        "@elixir_1_18_4//:bin/elixir",
        "@elixir_1_18_4//:elixir",
        "@envoy_proxy_test_bin//:binary",
        "@hex_archive//file",
        "@otp_ubuntu2204_amd64//:Install",
        "@otp_ubuntu2204_amd64//:otp",
        "@rebar3//file",
    ],
    outs = ["mix_test.txt"],
    cmd = "ENVOY_BIN=\"$$PWD/$(location @envoy_proxy_test_bin//:binary)\" " +
          "SUBSTRATE_ADAPTER_BIN=\"$$PWD/$(location //projects/session-mesh/adapters/substrate:substrate-adapter)\" " +
          "KUBERNETES_ADAPTER_BIN=\"$$PWD/$(location //projects/session-mesh/adapters/kubernetes:kubernetes-adapter)\" " +
          "METER_ADAPTER_BIN=\"$$PWD/$(location //projects/session-mesh/adapters/meter:meter-adapter)\" " +
          "MIX_REBAR3_SRC=\"$(location @rebar3//file)\" " +
          "MIX_GENERATED_PB_SRCS=\"$(locations //projects/session-mesh/proto/mesh/v1:elixir_srcs)\" " +
          "$(location //bazel/erlang:mix_test.sh) \"$(location @otp_ubuntu2204_amd64//:Install)\" " +
          "\"$(location @elixir_1_18_4//:bin/elixir)\" \"$(location :mix.exs)\" \"$@\" " +
          "\"$(location @hex_archive//file)\" $(locations //bazel/erlang:hex_tarballs)",
    tags = ["verification"],
    tools = [
        "//bazel/erlang:mix_setup.sh",
        "//bazel/erlang:mix_test.sh",
    ],
)
