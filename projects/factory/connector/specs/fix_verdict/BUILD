load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

# The Go packages that tla-manifest.toml anchors.
_ANCHORED_SRCS = [
    "//projects/factory/connector/dispatch:tla_anchored_srcs",
    "//projects/factory/connector/planner:tla_anchored_srcs",
    "//projects/factory/connector/store:tla_anchored_srcs",
]

# invariant: HOME-1522-1
# invariant: HOME-1522-2
# invariant: HOME-1522-3
# invariant: HOME-1522-4
# TLC checks of the fix verdict model (README.md, HOME-1522). Each config
# ends in under 10 seconds on four cores. One list declares the tlc_test
# targets and feeds fix_verdict_lint_test (//bazel/tla:lint_spec.py).
tla_spec_tests(
    name = "fix_verdict_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "fix_verdict.tla",
    tests = [
        {
            "name": "fix_verdict_%s_test" % shape if shape else "fix_verdict_test",
            "cfg": "fix_verdict_%s.cfg" % shape if shape else "fix_verdict.cfg",
            "size": "small",
            "stop_after": 50,
        }
        for shape in [
            "",
            "confound",
            "polls",
        ]
    ] + [
        # Non-vacuity: TLC must reach an accepted fix.
        {
            "name": "fix_verdict_witness_test",
            "cfg": "fix_verdict_witness.cfg",
            "expect": "fail",
            "invariant": "NoAcceptedVerdict",
            "witness": True,
            "size": "small",
            "stop_after": 50,
        },
    ] + [
        # Each broken protocol must fail the invariant it targets.
        {
            "name": "fix_verdict_bug_%s_test" % bug,
            "cfg": "fix_verdict_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 50,
        }
        for bug, invariant in [
            ("early_verdict", "NoEarlyVerdict"),
            ("skip_rollout", "VerdictNeedsRollout"),
            ("merge_start", "WindowFromRollout"),
            ("reopen", "VerdictFinal"),
            ("blind_write", "OneVerdictWrite"),
            ("no_pending_check", "NoRefileWhilePending"),
            ("no_cause_check", "RejectedNeedsNewCause"),
            ("ignore_revert", "RevertedIsRejected"),
            ("ignore_supersede", "SupersededIsInconclusive"),
            ("unsettled_peer", "SupersededIsInconclusive"),
            ("no_sample_check", "LowSampleInconclusive"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "fix_verdict_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)
