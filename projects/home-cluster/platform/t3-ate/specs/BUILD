load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

# The Go packages that tla-manifest.toml anchors.
_ANCHORED_SRCS = [
    "//projects/home-cluster/platform/t3-ate/acp:tla_anchored_srcs",
    "//projects/home-cluster/platform/t3-ate/bridge:tla_anchored_srcs",
]

# TLC and everystate checks of the t3-ate thread/session/turn lifecycle (README.md).
tla_spec_tests(
    name = "thread_lifecycle_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "thread_lifecycle.tla",
    tests = [
        {
            "name": "thread_lifecycle_test",
            "cfg": "thread_lifecycle.cfg",
            "size": "small",
            "stop_after": 30,
        },
        # Non-vacuity: TLC must reach a full bind -> delete -> rotate -> re-bind -> end_turn cycle.
        {
            "name": "thread_lifecycle_witness_test",
            "cfg": "thread_lifecycle_witness.cfg",
            "expect": "fail",
            "invariant": "NoReboundAfterDelete",
            "witness": True,
            "size": "small",
            "stop_after": 30,
        },
    ] + [
        # Each broken protocol must fail the safety invariant it targets.
        {
            "name": "thread_lifecycle_bug_%s_test" % bug,
            "cfg": "thread_lifecycle_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 30,
        }
        for bug, invariant in [
            ("switch_agent_while_bound", "AgentMatchesBoundSession"),
            ("reuse_create_key_after_delete", "NoSendToDeletedSession"),
            ("silent_truncated_stream", "NoSilentTruncatedTurn"),
            ("skip_tool_settlement", "NoOrphanedToolCalls"),
            ("skip_revert_on_crash", "NoStreamingOnCrashedSession"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode initially per docs/agents/evolution.md.
tla_drift_test(
    name = "thread_lifecycle_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)

filegroup(
    name = "model_inputs",
    srcs = glob([
        "*.cfg",
        "*.tla",
    ]) + glob(
        [
            "*.json",
            "*.jsonl",
        ],
        allow_empty = True,
        exclude = ["tla-manifest.lock.json"],
    ),
    visibility = ["//projects/home-cluster/platform/t3-ate:__pkg__"],
)
