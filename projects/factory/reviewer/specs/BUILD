load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

_ANCHORED_SRCS = [
    "//projects/factory/connector/dispatch:delivery.go",
    "//projects/factory/connector/github:client.go",
    "//projects/factory/connector/store:delivery.go",
    "//projects/factory/connector/store:delivery_metrics_rounds.go",
    "//projects/factory/reviewer/review:report.go",
    "//projects/factory/reviewer/review:rounds.go",
]

# invariant: HOME-1519-1
# invariant: HOME-1519-2
# invariant: HOME-1519-3
# invariant: HOME-1519-4
# invariant: HOME-1519-5
# TLC checks of the review and CI round classes (README.md, HOME-1519). The
# correct config checks about 1.2 million states in about 30 seconds on two
# cores. Each broken config fails in about one second. One list declares the
# tlc_test targets and feeds review_rounds_lint_test (//bazel/tla:lint_spec.py).
tla_spec_tests(
    name = "review_rounds_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "review_rounds.tla",
    tests = [
        {
            "name": "review_rounds_test",
            "cfg": "review_rounds.cfg",
        },
    ] + [
        # Non-vacuity: TLC must reach a late class and a flake.
        {
            "name": "review_rounds_witness_%s_test" % witness,
            "cfg": "review_rounds_witness_%s.cfg" % witness,
            "expect": "fail",
            "invariant": invariant,
            "witness": True,
            "size": "small",
            "stop_after": 30,
        }
        for witness, invariant in [
            ("late", "NoLateRecorded"),
            ("flake", "NoFlakeMeasured"),
        ]
    ] + [
        # Each broken classifier, recorder or snapshot must fail the
        # invariant it targets.
        {
            "name": "review_rounds_bug_%s_test" % bug,
            "cfg": "review_rounds_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 30,
        }
        for bug, invariant in [
            ("no_missed", "OneClass"),
            ("late_since_previous", "LateSound"),
            ("late_on_rebase", "LateSound"),
            ("rereview_append", "NoDoubleCount"),
            ("unknown_in_rate", "UnknownOutsideRates"),
            ("flake_any_tree", "FlakeSameTree"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "review_rounds_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)

# invariant: HOME-1728-1
# Bounded wait for a review slot (review_start.tla, HOME-1728). Checks about
# 1,100 states in seconds. The broken protocol must fail StarvedBounded.
tla_spec_tests(
    name = "review_start_lint_test",
    spec = "review_start.tla",
    tests = [
        {
            "name": "review_start_test",
            "cfg": "review_start.cfg",
        },
        # Non-vacuity: TLC must reach a low head started ahead of a high one.
        {
            "name": "review_start_witness_test",
            "cfg": "review_start_witness.cfg",
            "expect": "fail",
            "invariant": "NoPromotion",
            "witness": True,
        },
        {
            "name": "review_start_bug_no_aging_test",
            "cfg": "review_start_bug_no_aging.cfg",
            "expect": "fail",
            "invariant": "StarvedBounded",
        },
    ],
)

tla_spec_tests(
    name = "review_session_lint_test",
    spec = "review_session.tla",
    tests = [
        {
            "name": "review_session_test",
            "cfg": "review_session.cfg",
        },
        {
            "name": "review_session_witness_test",
            "cfg": "review_session_witness.cfg",
            "expect": "fail",
            "invariant": "NoMixedLookup",
            "witness": True,
        },
        {
            "name": "review_session_bug_replay_test",
            "cfg": "review_session_bug_replay.cfg",
            "expect": "fail",
            "invariant": "LookupOwner",
        },
        {
            "name": "review_session_bug_inspect_test",
            "cfg": "review_session_bug_inspect.cfg",
            "expect": "fail",
            "invariant": "LookupOwner",
        },
        {
            "name": "review_session_bug_sweep_test",
            "cfg": "review_session_bug_sweep.cfg",
            "expect": "fail",
            "invariant": "SweepCoverage",
        },
    ],
)
