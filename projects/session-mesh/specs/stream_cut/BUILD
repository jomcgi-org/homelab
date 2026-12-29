# gazelle:ignore

load("//bazel/tla:lint.bzl", "tla_spec_tests")

filegroup(
    name = "oracle_inputs",
    srcs = glob([
        "*.cfg",
        "*.tla",
    ]),
    visibility = ["//projects/session-mesh/envoy-module/evaluator:__pkg__"],
)

tla_spec_tests(
    name = "stream_cut_lint_test",
    spec = "stream_cut.tla",
    tests = [
        {
            "name": "stream_cut_test",
            "cfg": "stream_cut.cfg",
            "size": "small",
            "stop_after": 60,
        },
        {
            "name": "stream_cut_witness_test",
            "cfg": "stream_cut_witness.cfg",
            "expect": "fail",
            "invariant": "NoReopenAfterCut",
            "witness": True,
            "size": "small",
            "stop_after": 60,
        },
        {
            "name": "stream_cut_bug_read_before_write_test",
            "cfg": "stream_cut_bug_read_before_write.cfg",
            "expect": "fail",
            "invariant": "NoZombieAfterLeaseExpiry",
            "size": "small",
            "stop_after": 60,
        },
    ],
)

tla_spec_tests(
    name = "warm_fast_path_lint_test",
    spec = "warm_fast_path.tla",
    tests = [
        {
            "name": "warm_fast_path_test",
            "cfg": "warm_fast_path.cfg",
            "size": "small",
            "stop_after": 60,
        },
        {
            "name": "warm_fast_path_witness_test",
            "cfg": "warm_fast_path_witness.cfg",
            "expect": "fail",
            "invariant": "NoSelectiveWarmReload",
            "witness": True,
            "size": "small",
            "stop_after": 60,
        },
        {
            "name": "warm_fast_path_bug_stale_policy_test",
            "cfg": "warm_fast_path_bug_stale_policy.cfg",
            "expect": "fail",
            "invariant": "NoZombieAfterAppliedPolicy",
            "size": "small",
            "stop_after": 60,
        },
    ],
)
