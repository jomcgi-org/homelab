load("//bazel/tla:defs.bzl", "tlc_test")

# TLC checks of the connector work item writer model (README.md). The CI
# bounds finish in under a minute on four cores. The large bound is the
# scheduled run's (20 min, 2 GiB) and stays out of CI.

_SPEC = "work_item_writer.tla"

tlc_test(
    name = "work_item_writer_test",
    cfg = "work_item_writer.cfg",
    spec = _SPEC,
)

tlc_test(
    name = "work_item_writer_edits_test",
    cfg = "work_item_writer_edits.cfg",
    spec = _SPEC,
)

# Non-vacuity: TLC must reach a reassigned turn after a takeover.
tlc_test(
    name = "work_item_writer_witness_test",
    cfg = "work_item_writer_witness.cfg",
    expect = "fail",
    invariant = "NoReassignedTurnAfterTakeover",
    spec = _SPEC,
)

# Each deliberately broken protocol must fail the invariant it targets.
[
    tlc_test(
        name = "work_item_writer_bug_%s_test" % bug,
        cfg = "work_item_writer_bug_%s.cfg" % bug,
        expect = "fail",
        invariant = invariant,
        spec = _SPEC,
    )
    for bug, invariant in [
        ("close_on_timeout", "ClosedMeansStopped"),
        ("expiry_without_scan", "ClosedMeansStopped"),
        ("no_cancel_fence", "OneActiveWriter"),
        ("rerender_retry", "RetransmitSameBytes"),
        ("late_send", "OneActiveWriter"),
    ]
]

# Scheduled bound. "manual" keeps it out of //...; name the target to run it.
tlc_test(
    name = "work_item_writer_large_test",
    size = "enormous",
    cfg = "work_item_writer_large.cfg",
    spec = _SPEC,
    stop_after = 1200,
    tags = ["manual"],
)
