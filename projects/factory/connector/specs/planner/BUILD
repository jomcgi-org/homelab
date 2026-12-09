load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

# The Go packages that tla-manifest.toml anchors.
_ANCHORED_SRCS = [
    "//projects/factory/connector/dispatch:tla_anchored_srcs",
    "//projects/factory/connector/planner:tla_anchored_srcs",
    "//projects/factory/connector/store:tla_anchored_srcs",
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
