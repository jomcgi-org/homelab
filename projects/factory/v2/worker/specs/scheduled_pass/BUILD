load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

_ANCHORED_SRCS = [
    "//projects/factory/v2/worker:live_wiring.go",
    "//projects/factory/v2/worker/activities:activities.go",
    "//projects/factory/v2/worker/intsec:apply.go",
    "//projects/factory/v2/worker/schedules:orphan_sweep.go",
    "//projects/factory/v2/worker/schedules:reconcile.go",
    "//projects/factory/v2/worker/workflows:scheduled_pass.go",
]

# TLC and everystate checks of a scheduled pass with a model turn (README.md).
# Each check ends in seconds. Each broken protocol must fail its invariant.
tla_spec_tests(
    name = "scheduled_pass_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "scheduled_pass.tla",
    tests = [
        {
            "name": "scheduled_pass_test",
            "cfg": "scheduled_pass.cfg",
            "size": "small",
            "stop_after": 50,
        },
        {
            "name": "scheduled_pass_live_test",
            "cfg": "scheduled_pass_live.cfg",
        },
        # Non-vacuity: TLC must end a firing of two turns after a cleanup that
        # failed.
        {
            "name": "scheduled_pass_witness_test",
            "cfg": "scheduled_pass_witness.cfg",
            "expect": "fail",
            "invariant": "NoLeakyFiring",
            "size": "small",
            "stop_after": 30,
            "witness": True,
        },
    ] + [
        {
            "name": "scheduled_pass_bug_%s_test" % bug,
            "cfg": "scheduled_pass_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 30,
        }
        for bug, invariant in [
            ("unpauses", "PauseHolds"),
            ("deaf_to_cancel", "CancelStops"),
            ("fails_outage", "RunKept"),
            ("short_placement", "RunKept"),
            ("misreads_exit", "RunKept"),
            ("cancel_drops_paid", "PaidIsApplied"),
            ("drops_paid_turn", "PaidIsApplied"),
            ("rewrites_record", "RunKept"),
            ("files_blind", "OneTicket"),
            ("files_by_verdict", "OneTicket"),
            ("blind_to_record", "OneTicket"),
            ("short_grant", "TurnKept"),
            ("stale_sweep", "TurnKept"),
            ("applies_first", "WorkerFreed"),
            ("unswept", "OrphanSwept"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "scheduled_pass_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)
