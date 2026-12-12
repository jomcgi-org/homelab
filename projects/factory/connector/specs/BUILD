load("//bazel/tla:defs.bzl", "tlc_test")
load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

# The Go packages that tla-manifest.toml anchors.
_ANCHORED_SRCS = [
    "//projects/factory/connector/config:tla_anchored_srcs",
    "//projects/factory/connector/dispatch:tla_anchored_srcs",
    "//projects/factory/connector/kagent:tla_anchored_srcs",
    "//projects/factory/connector/store:tla_anchored_srcs",
]

# TLC checks of the connector work item writer model (README.md). The CI
# bounds finish in under a minute on four cores. The large bound is the
# scheduled run's (20 min, 2 GiB) and stays out of CI.
filegroup(
    name = "writer_model_inputs",
    srcs = glob(
        [
            "*.tla",
            "*.cfg",
            "*.json",
            "*.jsonl",
        ],
        allow_empty = True,
        exclude = ["tla-manifest.lock.json"],
    ),
    visibility = ["//projects/factory/connector/dispatch:__pkg__"],
)

#
# One list declares the tlc_test targets and feeds work_item_writer_lint_test
# (//bazel/tla:lint_spec.py), which needs the expectation of each config.
tla_spec_tests(
    name = "work_item_writer_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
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
        {
            "name": "work_item_writer_cleanup_test",
            "cfg": "work_item_writer_cleanup.cfg",
        },
        {
            "name": "work_item_writer_cleanup_witness_test",
            "cfg": "work_item_writer_cleanup_witness.cfg",
            "expect": "fail",
            "invariant": "NoReplacementSweep",
            "witness": True,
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

# Coder slots and kagent session lifecycle (README.md, session_slots.tla;
# HOME-1516). The CI bound finishes in seconds. Each broken protocol
# reproduces one 2026-12-04 slot leak and must fail its invariant.
tla_spec_tests(
    name = "session_slots_lint_test",
    spec = "session_slots.tla",
    tests = [
        {
            "name": "session_slots_test",
            "cfg": "session_slots.cfg",
        },
        # Non-vacuity: TLC must reach a retry in a fresh session.
        {
            "name": "session_slots_witness_test",
            "cfg": "session_slots_witness.cfg",
            "expect": "fail",
            "invariant": "NoFreshSession",
            "witness": True,
        },
        # Non-vacuity: the healer must revert a wedged session (HOME-1536).
        {
            "name": "session_slots_heal_witness_test",
            "cfg": "session_slots_heal_witness.cfg",
            "expect": "fail",
            "invariant": "NoHealedSession",
            "witness": True,
        },
    ] + [
        {
            "name": "session_slots_bug_%s_test" % bug,
            "cfg": "session_slots_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
        }
        for bug, invariant in [
            ("same_session_retry", "SlotProgresses"),
            ("pool_only_atelet", "SlotProgresses"),
            ("send_after_fence", "NoSendToFenced"),
            ("no_healer", "WedgeResolves"),
            ("connector_replacement_no_branch", "SlotProgresses"),
        ]
    ],
)

# Automatic fencing attestation of recovery holds (README.md,
# recovery_hold.tla; HOME-1557). The CI bound finishes in seconds. Each
# broken protocol must fail its property.
tla_spec_tests(
    name = "recovery_hold_lint_test",
    spec = "recovery_hold.tla",
    tests = [
        {
            "name": "recovery_hold_test",
            "cfg": "recovery_hold.cfg",
        },
        # Non-vacuity: TLC must reach a hold that the connector released.
        {
            "name": "recovery_hold_witness_test",
            "cfg": "recovery_hold_witness.cfg",
            "expect": "fail",
            "invariant": "NoAutoRelease",
            "witness": True,
        },
    ] + [
        {
            "name": "recovery_hold_bug_%s_test" % bug,
            "cfg": "recovery_hold_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
        }
        for bug, invariant in [
            ("no_auto_attest", "FencedResolves"),
            ("attest_idle", "NoUnfencedRelease"),
            ("attest_deleting", "NoUnfencedRelease"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "work_item_writer_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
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

tlc_test(
    # invariant: HOME-1524-1
    name = "review_round_test",
    cfg = "review_round.cfg",
    spec = "review_round.tla",
)

tlc_test(
    name = "review_round_witness_test",
    cfg = "review_round_witness.cfg",
    expect = "fail",
    invariant = "NoRetryPush",
    spec = "review_round.tla",
)

tlc_test(
    name = "review_round_no_retry_test",
    cfg = "review_round_no_retry.cfg",
    expect = "fail",
    invariant = "ParkedPR",
    spec = "review_round.tla",
)

tlc_test(
    name = "review_round_two_turn_test",
    cfg = "review_round_two_turn.cfg",
    spec = "review_round.tla",
)

tlc_test(
    name = "review_round_one_retry_test",
    cfg = "review_round_one_retry.cfg",
    expect = "fail",
    invariant = "ParkedPR",
    spec = "review_round.tla",
)

tlc_test(
    name = "capacity_epochs_test",
    cfg = "capacity_epochs_normal.cfg",
    spec = "capacity_epochs.tla",
)

tlc_test(
    name = "capacity_epochs_latest_only_test",
    cfg = "capacity_epochs_latest.cfg",
    expect = "fail",
    invariant = "WeeklyCoverage",
    spec = "capacity_epochs.tla",
)
