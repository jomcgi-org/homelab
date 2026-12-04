load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

# The code that tla-manifest.toml anchors.
_ANCHORED_SRCS = [
    "//projects/factory/connector/dispatch:tla_anchored_srcs",
    "//projects/factory/connector/store:tla_anchored_srcs",
    "//projects/factory/reviewer/eval:tla_anchored_srcs",
]

# invariant: HOME-1520-1
# TLC and everystate checks of the escaped-defect scan, snapshot and replay
# cases (README.md). Each config ends in under 10 seconds. One list declares
# the tlc_test targets and feeds escaped_defects_lint_test.
tla_spec_tests(
    name = "escaped_defects_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "escaped_defects.tla",
    tests = [
        {
            "name": "escaped_defects_test",
            "cfg": "escaped_defects.cfg",
            "size": "small",
            "stop_after": 50,
        },
        # Non-vacuity: TLC must reach a rated week whose defect has a case.
        {
            "name": "escaped_defects_witness_test",
            "cfg": "escaped_defects_witness.cfg",
            "expect": "fail",
            "invariant": "NoCaseInRatedWeek",
            "witness": True,
            "size": "small",
            "stop_after": 50,
        },
    ] + [
        # Each broken protocol must fail the invariant it targets.
        {
            "name": "escaped_defects_bug_%s_test" % bug,
            "cfg": "escaped_defects_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 50,
        }
        for bug, invariant in [
            ("no_lag", "CompleteMatchesMain"),
            ("advance_first", "CompleteMatchesMain"),
            ("page_to_bound", "CompleteMatchesMain"),
            ("no_unique_key", "OneRowPerDefect"),
            ("revert_counted", "OnlyFixesConfirmed"),
            ("zero_open", "RateOnlyWhenComplete"),
            ("case_unconfirmed", "NoCaseWithoutConfirmed"),
            ("case_twice", "AtMostOneCase"),
            ("lapse_unshown", "LapseOnlyShown"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored code. Observe mode:
# the test prints the drift and passes. Exit rule (docs/agents/evolution.md):
# set observe = False after 10 PRs changed an anchored file, when each drift
# that the test printed named a change the model had to follow.
tla_drift_test(
    name = "escaped_defects_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)
