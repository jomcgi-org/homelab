# gazelle:ignore

load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//projects/factory/v2/seeds/evaluator:oracle.bzl", "locked_package", "oracle_layer")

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
    "//projects/factory/v2/evaluation:cg_summary.py",
    "BUILD",
    "compare.py",
    "gate",
    "gate_test.sh",
    "guard.rs",
    "kani_harness.rs",
    "microbench.rs",
    "oracle.rs",
    "oracle_driver.rs",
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
        "//projects/factory/v2/evaluation:cg_summary.py": "cg_summary.py",
        "compare.py": "compare.py",
        "guard.rs": "guard.rs",
        "oracle_driver.rs": "oracle_driver.rs",
        "gate": "gate",
        "kani_harness.rs": "kani_harness.rs",
        "oracle.rs": "oracle.rs",
        # Freeze the baseline only in the layer. The same paths in the tree
        # are editable, so they stay out of oracle.sha256.
        "//projects/factory/discord/render:src/chart.rs": "reference/chart.rs",
        "//projects/factory/discord/render:src/table.rs": "reference/table.rs",
        "//projects/factory/discord/render:src/theme.rs": "reference/theme.rs",
        "microbench.rs": "microbench.rs",
        "renderer.rs": "renderer.rs",
        ":input_test_list": "input_test.list",
        ":oracle_sha256": "oracle.sha256",
    },
    sources = ["//projects/factory/discord/render:oracle_sources"],
    target_compatible_with = LINUX_AMD64,
    visibility = ["//projects/factory/v2/seeds/evaluator:__pkg__"],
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
        "$(rootpath :valgrind)",
        "$(rootpath //bazel/kani:layer)",
    ],
    data = ORACLE_INPUTS + [
        ":layer",
        ":valgrind",
        "//bazel/kani:layer",
        "//projects/factory/discord/render:editable",
    ],
    target_compatible_with = LINUX_AMD64,
)
