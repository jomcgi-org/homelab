load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

_ANCHORED_SRCS = [
    "//projects/factory/connector/dispatch:planner.go",
    "//projects/factory/connector/dispatch:planner_runs.go",
    "//projects/factory/connector/dispatch:transcript.go",
    "//projects/factory/connector/planner:proposals.go",
    "//projects/factory/connector/store:planner.go",
]

# TLC and everystate checks of planner scheduling, multi-artifact extraction,
# proposal validation and the consecutive-failure circuit breaker (README.md).
# Each broken protocol must fail its target invariant.
tla_spec_tests(
    name = "planner_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "planner.tla",
    tests = [
        {
            "name": "planner_test",
            "cfg": "planner.cfg",
        },
        # Non-vacuity: TLC must reach both a multi-step narration turn accepted
        # cleanly and a genuine circuit breaker trip from unhealthy runs.
        {
            "name": "planner_witness_test",
            "cfg": "planner_witness.cfg",
            "expect": "fail",
            "invariant": "NoMultiStepThenBreaker",
            "witness": True,
        },
    ] + [
        {
            "name": "planner_bug_%s_test" % bug,
            "cfg": "planner_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
        }
        for bug, invariant in [
            ("concat_artifacts", "HealthyRunsNeverTripBreaker"),
            ("ignore_breaker", "NoAdmitWhenBreakerOpen"),
            ("report_before_assessment", "AssessmentBeforeReport"),
            ("skip_single_slot", "SingleActiveRun"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
tla_drift_test(
    name = "planner_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)
