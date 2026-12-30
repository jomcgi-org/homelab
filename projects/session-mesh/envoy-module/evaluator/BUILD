# gazelle:ignore

load("@rules_shell//shell:sh_test.bzl", "sh_test")
load(":oracle.bzl", "locked_package", "oracle_layer")

# The evaluator of projects/factory/v2 has no network, so it cannot run Bazel. CI
# builds what the gates need, and //projects/factory/v2/seeds/evaluator carries it.

LINUX_AMD64 = [
    "@platforms//os:linux",
    "@platforms//cpu:x86_64",
]

# The names of the tests that a candidate must keep.
[
    genrule(
        name = name + "_list",
        testonly = False,
        outs = [name + ".list"],
        cmd = "$(execpath %s) --list --format terse | sed -n 's/: test$$//p' | LC_ALL=C sort >$@ && test -s $@" % test,
        target_compatible_with = LINUX_AMD64,
        tools = [test],
    )
    for name, test in {
        "core_test": "//projects/session-mesh/envoy-module:core_test",
        "loom_test": "//projects/session-mesh/envoy-module:state_loom_test",
    }.items()
]

ORACLE_INPUTS = [
    "microbench.rs",
    "//projects/session-mesh/benchmarks:oracle_inputs",
    "//projects/session-mesh/control:test/support/fast_path_conformance.json",
    "//projects/session-mesh/envoy-module:oracle_inputs",
    "//projects/session-mesh/specs/stream_cut:oracle_inputs",
]

genrule(
    name = "oracle_sha256",
    srcs = ORACLE_INPUTS,
    outs = ["oracle.sha256"],
    cmd = "sha256sum %s | LC_ALL=C sort -k 2 >$@" % " ".join(["$(execpaths %s)" % i for i in ORACLE_INPUTS]),
)

oracle_layer(
    name = "layer",
    core = [
        "@mesh_envoy_crates//:base64",
        "@mesh_envoy_crates//:ed25519-dalek",
        "@mesh_envoy_crates//:hmac",
        "@mesh_envoy_crates//:libc",
        "@mesh_envoy_crates//:serde",
        "@mesh_envoy_crates//:serde_json",
        "@mesh_envoy_crates//:sha2",
    ],
    files = {
        "gate": "gate",
        "microbench.rs": "microbench.rs",
        ":core_test_list": "core_test.list",
        ":loom_test_list": "loom_test.list",
        ":oracle_sha256": "oracle.sha256",
        "//projects/session-mesh/benchmarks:loopback_test": "loopback_test",
        "//projects/session-mesh/control:release_tar": "session-mesh-release.tar",
        "//projects/session-mesh/deploy/bench/chart:baseline.yaml": "baseline.yaml",
        "//projects/session-mesh/envoy-module:envoy_test": "envoy_test",
        "@envoy_proxy_test_bin//:binary": "envoy",
    },
    glue = [
        "@envoy_dynamic_modules_sdk//:sdk",
        "@mesh_envoy_crates//:serde",
        "@mesh_envoy_crates//:serde_json",
    ],
    loom = ["@mesh_envoy_crates//:loom"],
    target_compatible_with = LINUX_AMD64,
    visibility = ["//projects/factory/v2/seeds/evaluator:__pkg__"],
)

# Valgrind as the image has it, so gate_test counts with the same version.
locked_package(
    name = "valgrind",
    contents = "@evaluator_seed_lock//:contents",
    package = "valgrind",
)

# Runs the gates of experiment.yaml on the sources of this commit.
sh_test(
    name = "gate_test",
    size = "large",
    srcs = ["gate_test.sh"],
    args = [
        "$(rootpath :layer)",
        "$(rootpath @everystate_linux_amd64//:everystate)",
        "$(rootpath @otp_ubuntu2204_amd64//:Install)",
        "$(rootpath :valgrind)",
    ],
    data = ORACLE_INPUTS + [
        ":layer",
        ":valgrind",
        "//projects/session-mesh/envoy-module:module_srcs",
        "@everystate_linux_amd64//:everystate",
        "@otp_ubuntu2204_amd64//:Install",
        "@otp_ubuntu2204_amd64//:otp",
    ],
    target_compatible_with = LINUX_AMD64,
)
