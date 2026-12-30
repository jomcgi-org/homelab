# gazelle:ignore

load("@rules_shell//shell:sh_test.bzl", "sh_test")
load(":oracle.bzl", "oracle_layer")

# The evaluator of projects/factory/v2 has no network, so it cannot run Bazel. CI
# builds what the gates need, and //projects/factory/v2/seeds/evaluator carries it.

LINUX_AMD64 = [
    "@platforms//os:linux",
    "@platforms//cpu:x86_64",
]

CORPUS = glob(["corpus/*.json"])

# The pinned pull requests of the live replay, without their answers.
LIVE_FIXTURES = {
    "//projects/factory/reviewer/eval:fixtures/%s.json" % name: "live-fixtures/%s.json" % name
    for name in [
        "manifest",
        "7894",
        "7914",
        "7970",
        "8032",
        "8280",
        "8307",
        "8318",
        "8348",
        "8400",
        "8418",
        "8421",
        "8508",
        "8973",
        "9056",
    ]
}

ORACLE_INPUTS = CORPUS + LIVE_FIXTURES.keys() + [
    "replay_eval.go",
    "stage_live.go",
    "//projects/factory/v2/worker/review:oracle_inputs",
]

genrule(
    name = "oracle_sha256",
    srcs = ORACLE_INPUTS,
    outs = ["oracle.sha256"],
    cmd = "sha256sum %s | LC_ALL=C sort -k 2 >$@" % " ".join(["$(execpaths %s)" % i for i in ORACLE_INPUTS]),
)

# The names of the tests that a candidate must keep.
genrule(
    name = "review_test_list",
    srcs = ["//projects/factory/v2/worker/review:oracle_tests"],
    outs = ["review_test.list"],
    cmd = "sed -n 's/^func \\(Test[A-Za-z0-9_]*\\)(t \\*testing\\.T) {.*/\\1/p' $(SRCS) | LC_ALL=C sort >$@ && test -s $@",
)

oracle_layer(
    name = "layer",
    files = {
        "gate": "gate",
        "replay_eval.go": "replay_eval.go",
        "stage_live.go": "stage_live.go",
        ":oracle_sha256": "oracle.sha256",
        ":review_test_list": "review_test.list",
    } | {f: f for f in CORPUS} | LIVE_FIXTURES,
    package = "//projects/factory/v2/worker/review",
    target_compatible_with = LINUX_AMD64,
    test_deps = [
        "//projects/factory/v2/worker/payloadguard",
        "@io_temporal_go_sdk//testsuite",
    ],
    visibility = [
        "//projects/factory/v2/seeds/evaluator:__pkg__",
        "//projects/factory/v2/seeds/replay-evaluator:__pkg__",
    ],
)

# Runs the gates of experiment.yaml on the sources of this commit.
sh_test(
    name = "gate_test",
    size = "medium",
    srcs = ["gate_test.sh"],
    args = ["$(rootpath :layer)"],
    data = ORACLE_INPUTS + [
        ":layer",
        "//projects/factory/v2/worker/review:experiment_surface",
    ],
    target_compatible_with = LINUX_AMD64,
)
