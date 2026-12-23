# gazelle:ignore

load("//bazel/tla:lint.bzl", "tla_spec_tests")

tla_spec_tests(
    name = "session_lifecycle_lint_test",
    spec = "session_lifecycle.tla",
    tests = [
        {
            "name": "session_lifecycle_test",
            "cfg": "session_lifecycle.cfg",
            "size": "small",
            "stop_after": 60,
        },
        {
            "name": "session_lifecycle_witness_test",
            "cfg": "session_lifecycle_witness.cfg",
            "expect": "fail",
            "invariant": "NoPostDrainRetry",
            "witness": True,
            "size": "small",
            "stop_after": 60,
        },
        {
            "name": "session_lifecycle_bug_no_handoff_test",
            "cfg": "session_lifecycle_bug_no_handoff.cfg",
            "expect": "fail",
            "invariant": "NoLostPendingAskOnDrain",
            "size": "small",
            "stop_after": 60,
        },
    ],
)
