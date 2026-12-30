# gazelle:ignore

load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//projects/session-mesh/envoy-module/evaluator:oracle.bzl", "locked_package", "oracle_layer")

LINUX_AMD64 = [
    "@platforms//os:linux",
    "@platforms//cpu:x86_64",
]

genrule(
    name = "input_test_list",
    testonly = False,
    outs = ["input_test.list"],
    cmd = "$(execpath //projects/factory/discord/render:input_test) --list --format terse | sed -n 's/: test$$//p' | LC_ALL=C sort >$@ && test -s $@",
    target_compatible_with = LINUX_AMD64,
    tools = ["//projects/factory/discord/render:input_test"],
)

ORACLE_INPUTS = [
    "BUILD",
    "gate",
    "gate_test.sh",
    "microbench.rs",
    "renderer.rs",
    "//projects/factory/discord/render:oracle_inputs",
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
        "@discord_render_crates//:serde_json",
        "@discord_render_crates//:tiny_http",
    ],
    directory = "discord-render-oracle",
    files = {
        "gate": "gate",
        "microbench.rs": "microbench.rs",
        "renderer.rs": "renderer.rs",
        ":input_test_list": "input_test.list",
        ":oracle_sha256": "oracle.sha256",
    },
    include_rust = False,
    sources = ["//projects/factory/discord/render:oracle_sources"],
    target_compatible_with = LINUX_AMD64,
    visibility = ["//projects/factory/v2/seeds/evaluator:__pkg__"],
)

# The seed already has /opt/envoy-oracle/rust. Supply only that part for the test.
oracle_layer(
    name = "compiler",
    testonly = True,
    target_compatible_with = LINUX_AMD64,
)

locked_package(
    name = "valgrind",
    contents = "@evaluator_seed_lock//:contents",
    package = "valgrind",
)

sh_test(
    name = "gate_test",
    size = "large",
    srcs = ["gate_test.sh"],
    args = [
        "$(rootpath :layer)",
        "$(rootpath :compiler)",
        "$(rootpath :valgrind)",
    ],
    data = ORACLE_INPUTS + [
        ":compiler",
        ":layer",
        ":valgrind",
        "//projects/factory/discord/render:editable",
    ],
    target_compatible_with = LINUX_AMD64,
)
