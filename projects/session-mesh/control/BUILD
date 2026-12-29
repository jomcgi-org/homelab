load("@rules_shell//shell:sh_test.bzl", "sh_test")

filegroup(
    name = "srcs",
    srcs = ["mix.exs"] + glob([
        "config/**",
        "lib/**",
        "test/**",
    ]),
    visibility = ["//visibility:public"],
)

exports_files([
    "mix.exs",
    # The Rust side of the warm path runs the same requests.
    "test/support/fast_path_conformance.json",
])

# Compile the Hex dependencies once. Keep lib/, config/ and test/ out of the
# inputs, so that a code change reuses the result.
genrule(
    name = "mix_deps_test",
    srcs = [
        "mix.exs",
        "//bazel/erlang:hex_tarballs",
        "@elixir_1_18_4//:bin/elixir",
        "@elixir_1_18_4//:elixir",
        "@hex_archive//file",
        "@otp_ubuntu2204_amd64//:Install",
        "@otp_ubuntu2204_amd64//:otp",
        "@rebar3//file",
    ],
    outs = ["mix_deps_test.tar"],
    cmd = "MIX_ENV=test MIX_REBAR3_SRC=\"$(location @rebar3//file)\" " +
          "$(location //bazel/erlang:mix_deps.sh) \"$(location @otp_ubuntu2204_amd64//:Install)\" " +
          "\"$(location @elixir_1_18_4//:bin/elixir)\" \"$(location :mix.exs)\" \"$@\" " +
          "\"$(location @hex_archive//file)\" $(locations //bazel/erlang:hex_tarballs)",
    tools = [
        "//bazel/erlang:mix_deps.sh",
        "//bazel/erlang:mix_setup.sh",
    ],
)

# The tests that start the default epmd stay in one shard: shards can share a
# network, and the end of one shard can stop the epmd that it started.
_CLUSTER_TESTS = [
    "test/mesh/cluster_3node_test.exs",
    "test/mesh/meter_cluster_test.exs",
    "test/mesh/rate_lease_test.exs",
    "test/mesh/soak_upgrade_test.exs",
]

# Slow files that ExUnit runs one at a time.
_SERIAL_TESTS = [
    "test/mesh/cluster_tls_test.exs",
    "test/mesh/durable_stores_test.exs",
    "test/mesh/envoy_headers_property_test.exs",
    "test/mesh/envoy_integration_test.exs",
    "test/mesh/ingress_convergence_test.exs",
    "test/mesh/meter_budget_race_test.exs",
    "test/mesh/meter_stateful_fuzz_test.exs",
    "test/mesh/review_core_regression_test.exs",
    "test/mesh/runtime_pool_test.exs",
]

# A new test file goes to the "async" shard. mix_exunit_test checks the split.
# envoy_module_e2e_test uses modules of stream_proxy_test and meter_service_test,
# so keep the three in one shard.
_SHARDS = {
    "async": glob(
        ["test/**/*_test.exs"],
        exclude = _CLUSTER_TESTS + _SERIAL_TESTS,
    ),
    "cluster": _CLUSTER_TESTS,
    "serial": _SERIAL_TESTS,
}

[
    genrule(
        name = "mix_test_" + shard,
        srcs = [
            ":mix_deps_test",
            ":srcs",
            "mix.exs",
            "//projects/session-mesh/adapters/kubernetes:kubernetes-adapter",
            "//projects/session-mesh/adapters/meter:meter-adapter",
            "//projects/session-mesh/adapters/substrate:substrate-adapter",
            "//projects/session-mesh/envoy-module:libmesh_envoy",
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
        outs = ["mix_test_" + shard + ".txt"],
        cmd = "for f in $(locations @postgres_test//:postgres); do " +
              "case $$f in */bin/initdb) export POSTGRES_BIN_DIR=\"$$PWD/$${f%/initdb}\"; break;; esac; done; " +
              "test -x \"$$POSTGRES_BIN_DIR/postgres\"; " +
              "ENVOY_BIN=\"$$PWD/$(location @envoy_proxy_test_bin//:binary)\" " +
              "ENVOY_MODULE_DIR=\"$$PWD/$$(dirname $(location //projects/session-mesh/envoy-module:libmesh_envoy))\" " +
              "SUBSTRATE_ADAPTER_BIN=\"$$PWD/$(location //projects/session-mesh/adapters/substrate:substrate-adapter)\" " +
              "KUBERNETES_ADAPTER_BIN=\"$$PWD/$(location //projects/session-mesh/adapters/kubernetes:kubernetes-adapter)\" " +
              "METER_ADAPTER_BIN=\"$$PWD/$(location //projects/session-mesh/adapters/meter:meter-adapter)\" " +
              "MIX_REBAR3_SRC=\"$(location @rebar3//file)\" " +
              "MIX_DEPS_TAR=\"$(location :mix_deps_test)\" " +
              "MIX_GENERATED_PB_SRCS=\"$(locations //projects/session-mesh/proto/mesh/v1:elixir_srcs)\" " +
              "EXUNIT_FILES=\"" + " ".join(files) + "\" " +
              "$(location //bazel/erlang:mix_test.sh) \"$(location @otp_ubuntu2204_amd64//:Install)\" " +
              "\"$(location @elixir_1_18_4//:bin/elixir)\" \"$(location :mix.exs)\" \"$@\" " +
              "\"$(location @hex_archive//file)\"",
        tags = ["verification"],
        tools = [
            "//bazel/erlang:mix_setup.sh",
            "//bazel/erlang:mix_test.sh",
        ],
    )
    for shard, files in _SHARDS.items()
]

filegroup(
    name = "mix_test",
    srcs = [":mix_test_" + shard for shard in _SHARDS],
    tags = ["verification"],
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
    visibility = [
        "//projects/session-mesh/benchmarks:__pkg__",
        "//projects/session-mesh/envoy-module/evaluator:__pkg__",
        "//projects/session-mesh/image:__pkg__",
    ],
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

# Affected-target selection follows test rules. Building each data dependency
# runs its verification action before the wrapper checks the output marker.
genrule(
    name = "verification_wrapper",
    outs = ["verification_wrapper.sh"],
    cmd = """printf '%s\\n' '#!/bin/sh' 'test -s "$$1"' > "$@" """,
    executable = True,
)

sh_test(
    name = "mix_exunit_test",
    srcs = ["//bazel/erlang:exunit_shards_check.sh"],
    args = [
        "$(rootpath mix.exs)",
        "$(rootpaths :mix_test)",
    ],
    data = [
        "mix.exs",
        ":mix_test",
        ":srcs",
    ],
)

sh_test(
    name = "release_boot_smoke_test",
    srcs = [":verification_wrapper"],
    args = ["$(rootpath :release_boot_smoke)"],
    data = [":release_boot_smoke"],
)
