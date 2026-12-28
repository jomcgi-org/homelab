# gazelle:ignore

load("//bazel/tla:lint.bzl", "tla_spec_tests")

tla_spec_tests(
    name = "spend_conservation_lint_test",
    spec = "spend_conservation.tla",
    tests = [
        {
            "name": "spend_conservation_test",
            "cfg": "spend_conservation.cfg",
            "size": "small",
            "stop_after": 60,
        },
        {
            "name": "spend_conservation_witness_test",
            "cfg": "spend_conservation_witness.cfg",
            "expect": "fail",
            "invariant": "NoFencedRecovery",
            "witness": True,
            "size": "small",
            "stop_after": 60,
        },
        {
            "name": "spend_conservation_bug_no_jti_lock_test",
            "cfg": "spend_conservation_bug_no_jti_lock.cfg",
            "expect": "fail",
            "invariant": "SingleJtiCapRespected",
            "size": "small",
            "stop_after": 60,
        },
        {
            "name": "spend_conservation_bug_reclaim_ignores_holds_test",
            "cfg": "spend_conservation_bug_reclaim_ignores_holds.cfg",
            "expect": "fail",
            "invariant": "EnvelopeConservation",
            "size": "small",
            "stop_after": 60,
        },
    ],
)
