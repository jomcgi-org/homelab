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
        "@postgres_test//:postgres",
        "@rebar3//file",
    ],
    outs = ["mix_test.txt"],
    cmd = "for f in $(locations @postgres_test//:postgres); do " +
          "case $$f in */bin/initdb) export POSTGRES_BIN_DIR=\"$$PWD/$${f%/initdb}\"; break;; esac; done; " +
          "test -x \"$$POSTGRES_BIN_DIR/postgres\"; " +
          "ENVOY_BIN=\"$$PWD/$(location @envoy_proxy_test_bin//:binary)\" " +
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

genrule(
    name = "release_tar",
    srcs = [
        ":srcs",
        "mix.exs",
        "//bazel/erlang:hex_tarballs",
        "//projects/session-mesh/proto/mesh/v1:elixir_srcs",
        "@elixir_1_18_4//:bin/elixir",
        "@elixir_1_18_4//:elixir",
        "@hex_archive//file",
        "@otp_ubuntu2204_amd64//:Install",
        "@otp_ubuntu2204_amd64//:otp",
        "@rebar3//file",
    ],
    outs = ["session-mesh-release.tar"],
    cmd = "MIX_REBAR3_SRC=\"$(location @rebar3//file)\" " +
          "MIX_GENERATED_PB_SRCS=\"$(locations //projects/session-mesh/proto/mesh/v1:elixir_srcs)\" " +
          "$(location //bazel/erlang:mix_release.sh) \"$(location @otp_ubuntu2204_amd64//:Install)\" " +
          "\"$(location @elixir_1_18_4//:bin/elixir)\" \"$(location :mix.exs)\" \"$@\" " +
          "\"$(location @hex_archive//file)\" $(locations //bazel/erlang:hex_tarballs)",
    tools = [
        "//bazel/erlang:mix_release.sh",
        "//bazel/erlang:mix_setup.sh",
    ],
    visibility = ["//projects/session-mesh/image:__pkg__"],
)

genrule(
    name = "release_boot_smoke",
    srcs = [
        ":release_tar",
        "@otp_ubuntu2204_amd64//:Install",
        "@otp_ubuntu2204_amd64//:otp",
    ],
    outs = ["release_boot_smoke.txt"],
    cmd = "ERL_CRASH_DUMP_BYTES=0 $(location //bazel/erlang:release_boot.sh) \"$(location @otp_ubuntu2204_amd64//:Install)\" " +
          "\"$(location :release_tar)\" \"$@\" 4000 /healthz",
    tags = ["verification"],
    tools = ["//bazel/erlang:release_boot.sh"],
)
