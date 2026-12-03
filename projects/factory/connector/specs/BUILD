load("//bazel/tla:lint.bzl", "tla_spec_tests")

# TLC checks of the connector work item writer model (README.md). The CI
# bounds finish in under a minute on four cores. The large bound is the
# scheduled run's (20 min, 2 GiB) and stays out of CI.
#
# One list declares the tlc_test targets and feeds work_item_writer_lint_test
# (//bazel/tla:lint_spec.py), which needs the expectation of each config.
tla_spec_tests(
    name = "work_item_writer_lint_test",
    spec = "work_item_writer.tla",
    tests = [
        {
            "name": "work_item_writer_test",
            "cfg": "work_item_writer.cfg",
        },
        {
            "name": "work_item_writer_edits_test",
            "cfg": "work_item_writer_edits.cfg",
        },
        # Non-vacuity: TLC must reach a reassigned turn after a takeover.
        {
            "name": "work_item_writer_witness_test",
            "cfg": "work_item_writer_witness.cfg",
            "expect": "fail",
            "invariant": "NoReassignedTurnAfterTakeover",
            "witness": True,
        },
        # Scheduled bound. "manual" keeps it out of //...; name the target to
        # run it.
        {
            "name": "work_item_writer_large_test",
            "cfg": "work_item_writer_large.cfg",
            "size": "enormous",
            "stop_after": 1200,
            "tags": ["manual"],
        },
    ] + [
        # Each deliberately broken protocol must fail the invariant it targets.
        {
            "name": "work_item_writer_bug_%s_test" % bug,
            "cfg": "work_item_writer_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
        }
        for bug, invariant in [
            ("close_on_timeout", "ClosedMeansStopped"),
            ("expiry_without_scan", "ClosedMeansStopped"),
            ("no_cancel_fence", "OneActiveWriter"),
            ("rerender_retry", "RetransmitSameBytes"),
            ("late_send", "OneActiveWriter"),
        ]
    ],
)

# The linter's own tests read these files (//bazel/tla:lint_spec_test).
filegroup(
    name = "lint_inputs",
    srcs = glob([
        "*.cfg",
        "*.tla",
    ]),
    visibility = ["//bazel/tla:__pkg__"],
)

# The preflight fidelity audit test parses this package as a real fixture.
filegroup(
    name = "fidelity_fixtures",
    srcs = ["BUILD"] + glob([
        "*.cfg",
        "*.tla",
    ]),
    visibility = ["//projects/factory/preflight:__pkg__"],
)
