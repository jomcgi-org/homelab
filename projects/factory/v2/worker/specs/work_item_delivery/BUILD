load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

_ANCHORED_SRCS = [
    "//projects/factory/v2/worker/author:activities.go",
    "//projects/factory/v2/worker/author:delivery.go",
    "//projects/factory/v2/worker/author:policy.go",
    "//projects/factory/v2/worker/author:pushguard.go",
    "//projects/factory/v2/worker/workflows:work_item.go",
]

# TLC and everystate checks of the delivery of a v2 work item (README.md).
# Each check ends in seconds. Each broken protocol must fail its invariant.
tla_spec_tests(
    name = "work_item_delivery_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "work_item_delivery.tla",
    tests = [
        {
            "name": "work_item_delivery_test",
            "cfg": "work_item_delivery.cfg",
            "size": "small",
            "stop_after": 50,
        },
        # Non-vacuity: TLC must merge a PR after an author round and a
        # re-queue.
        {
            "name": "work_item_delivery_witness_test",
            "cfg": "work_item_delivery_witness.cfg",
            "expect": "fail",
            "invariant": "NoRepairedMerge",
            "size": "small",
            "stop_after": 30,
            "witness": True,
        },
    ] + [
        {
            "name": "work_item_delivery_bug_%s_test" % bug,
            "cfg": "work_item_delivery_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 30,
        }
        for bug, invariant in [
            ("restarts", "RoundHasCause"),
            ("rereads_removal", "RoundHasCause"),
            ("landing_round", "RoundHasCause"),
            ("pinned_base", "RoundHasCause"),
            ("blames_author", "RoundHasCause"),
            ("requeues_red", "NoFutileRequeue"),
            ("uncapped_queue", "RoundsBounded"),
            ("ignores_red", "WaitHasOwner"),
            ("ignores_conflict", "WaitHasOwner"),
            ("keeps_head", "RunSurvives"),
            ("blind_create", "RunSurvives"),
            ("aborts_push", "RunSurvives"),
            ("fails_poll", "RunSurvives"),
            ("fails_turn", "RunSurvives"),
            ("fails_review", "RunSurvives"),
            ("drops_patch", "RunSurvives"),
            ("silent_park", "EndIsKnown"),
            ("silent_report", "EndIsKnown"),
            ("no_lease", "NoLostCommit"),
            ("blind_enqueue", "QueuedIsReady"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "work_item_delivery_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)
