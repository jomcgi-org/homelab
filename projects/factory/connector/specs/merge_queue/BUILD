load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

# The Go packages that tla-manifest.toml anchors.
_ANCHORED_SRCS = [
    "//projects/factory/connector/dispatch:tla_anchored_srcs",
    "//projects/factory/connector/store:tla_anchored_srcs",
]

# invariant: HOME-1513-1
# TLC and everystate checks of the merge queue delivery cycle (README.md).
# Each config ends in about one second. One list declares the tlc_test
# targets and feeds merge_queue_lint_test (//bazel/tla:lint_spec.py).
tla_spec_tests(
    name = "merge_queue_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "merge_queue.tla",
    tests = [
        {
            "name": "merge_queue_test",
            "cfg": "merge_queue.cfg",
            "size": "small",
            "stop_after": 60,
        },
        {
            "name": "merge_queue_conflict_only_test",
            "cfg": "merge_queue_conflict_only.cfg",
            "expect": "fail",
            "invariant": "NoStuckStalePR",
            "size": "small",
            "stop_after": 60,
        },
        # Non-vacuity: TLC must reach a merge of a re-queued head.
        {
            "name": "merge_queue_witness_test",
            "cfg": "merge_queue_witness.cfg",
            "expect": "fail",
            "invariant": "NoMergeAfterRequeue",
            "witness": True,
            "size": "small",
            "stop_after": 60,
        },
        # The protocol before HOME-1513 must fail: a removed head parks
        # with no alert.
        {
            "name": "merge_queue_bug_bar_head_test",
            "cfg": "merge_queue_bug_bar_head.cfg",
            "expect": "fail",
            "invariant": "NoSilentPark",
            "size": "small",
            "stop_after": 60,
        },
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "merge_queue_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)
