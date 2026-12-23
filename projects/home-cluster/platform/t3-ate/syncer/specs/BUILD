load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

_ANCHORED_SRCS = [
    "//projects/home-cluster/platform/t3-ate/cmd/t3-ate-sync:main.go",
    "//projects/home-cluster/platform/t3-ate/syncer:state.go",
    "//projects/home-cluster/platform/t3-ate/syncer:syncer.go",
    "//projects/home-cluster/platform/t3-ate/syncer:t3client.go",
]

# TLC and everystate checks of the T3 thread syncer (README.md).
# One list declares the tlc_test targets and feeds thread_sync_lint_test
# (//bazel/tla:lint_spec.py).
tla_spec_tests(
    name = "thread_sync_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "thread_sync.tla",
    tests = [
        {
            "name": "thread_sync_test",
            "cfg": "thread_sync.cfg",
            "size": "small",
            "stop_after": 60,
        },
        # Non-vacuity: TLC must reach a thread that the user keeps in Active
        # after its actor is gone.
        {
            "name": "thread_sync_witness_test",
            "cfg": "thread_sync_witness.cfg",
            "expect": "fail",
            "invariant": "NoKeptThread",
            "witness": True,
            "size": "small",
            "stop_after": 60,
        },
    ] + [
        # Each broken protocol must fail the invariant it targets.
        {
            "name": "thread_sync_bug_%s_test" % bug,
            "cfg": "thread_sync_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 60,
        }
        for bug, invariant in [
            ("absent_is_deleted", "DeletedMeansGone"),
            ("title_is_proof", "DeletedMeansGone"),
            ("state_is_section", "OverrideExplained"),
            ("title_is_record", "OverrideExplained"),
            ("no_write_ahead", "OverrideExplained"),
            ("late_save", "OverrideExplained"),
            ("failure_is_applied", "NeverStuck"),
            ("memory_only", "OverrideExplained"),
            ("memory_only_deleted", "DeletedStaysDeleted"),
            ("import_owned_actor", "OneThread"),
            ("import_without_list", "OverrideExplained"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "thread_sync_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)
