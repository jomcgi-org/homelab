load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

_ANCHORED_SRCS = [
    "//projects/factory/v2/artifacts/store:work_item.go",
    "//projects/factory/v2/worker:live_wiring.go",
    "//projects/factory/v2/worker/author:activities.go",
    "//projects/factory/v2/worker/author:compensation.go",
    "//projects/factory/v2/worker/workflows:work_item.go",
    "//projects/factory/v2/worker/workflows:workflows.go",
]

# TLC and everystate checks of an operator stop of a v2 work item
# (README.md). Each check ends in seconds. Each broken protocol must fail its
# invariant.
tla_spec_tests(
    name = "work_item_stop_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "work_item_stop.tla",
    tests = [
        {
            "name": "work_item_stop_test",
            "cfg": "work_item_stop.cfg",
            "size": "small",
            "stop_after": 30,
        },
        # Non-vacuity: TLC must reach a stop that closes a PR whose number the
        # run never got.
        {
            "name": "work_item_stop_witness_test",
            "cfg": "work_item_stop_witness.cfg",
            "expect": "fail",
            "invariant": "NoUnknownPRClosed",
            "size": "small",
            "stop_after": 30,
            "witness": True,
        },
    ] + [
        {
            "name": "work_item_stop_bug_%s_test" % bug,
            "cfg": "work_item_stop_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 30,
        }
        for bug, invariant in [
            ("deaf_backoff", "NoWriteAfterStop"),
            ("unread_stop", "NoWriteAfterStop"),
            ("dropped_stop", "StopSettled"),
            ("gives_up", "StopSettled"),
            ("blind_settle", "StopSettled"),
            ("undrained_continue", "StopSettled"),
            ("no_fence", "NoWriteAfterStop"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "work_item_stop_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)
