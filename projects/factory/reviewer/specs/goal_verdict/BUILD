load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

# The Go packages that tla-manifest.toml anchors.
_ANCHORED_SRCS = [
    "//projects/factory/reviewer/review:tla_anchored_srcs",
]

# TLC checks of the goal-check role verdict extraction and retry protocol.
# One list declares the tlc_test targets and feeds goal_verdict_lint_test
# (//bazel/tla:lint_spec.py).
tla_spec_tests(
    name = "goal_verdict_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "goal_verdict.tla",
    tests = [
        {
            "name": "goal_verdict_test",
            "cfg": "goal_verdict.cfg",
            "size": "small",
            "stop_after": 30,
        },
        # Non-vacuity: TLC must reach a passing PR with a punctuated role line
        # and an earlier narration artifact.
        {
            "name": "goal_verdict_witness_test",
            "cfg": "goal_verdict_witness.cfg",
            "expect": "fail",
            "invariant": "NoPunctuatedPass",
            "witness": True,
            "size": "small",
            "stop_after": 30,
        },
        # Each broken protocol must fail the invariant it targets.
        {
            "name": "goal_verdict_bug_parse_as_defect_test",
            "cfg": "goal_verdict_bug_parse_as_defect.cfg",
            "expect": "fail",
            "invariant": "NoFalseDefectOnPassingPR",
            "size": "small",
            "stop_after": 30,
        },
        {
            "name": "goal_verdict_bug_concat_artifacts_test",
            "cfg": "goal_verdict_bug_concat_artifacts.cfg",
            "expect": "fail",
            "invariant": "ValidReplyNotCorrupted",
            "size": "small",
            "stop_after": 30,
        },
    ],
)

tla_drift_test(
    name = "goal_verdict_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)
