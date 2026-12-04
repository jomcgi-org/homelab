load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

# The Go package that tla-manifest.toml anchors.
_ANCHORED_SRCS = ["//projects/factory/connector/internal/reaper:tla_anchored_srcs"]

# invariant: HOME-1457-2
# TLC and everystate checks of the worker reaper's lease (README.md). Each
# config ends in about one second. One list declares the tlc_test targets
# and feeds reaper_lease_lint_test (//bazel/tla:lint_spec.py).
tla_spec_tests(
    name = "reaper_lease_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    modules = ["//bazel/tla/packs:GoSqlAdvisoryLock.tla"],
    spec = "reaper_lease.tla",
    tests = [
        {
            "name": "reaper_lease_test",
            "cfg": "reaper_lease.cfg",
            "size": "small",
            "stop_after": 30,
        },
        # Non-vacuity: TLC must reach a second lease after a full release.
        {
            "name": "reaper_lease_witness_test",
            "cfg": "reaper_lease_witness.cfg",
            "expect": "fail",
            "invariant": "NoLeaseAfterRelease",
            "witness": True,
            "size": "small",
            "stop_after": 30,
        },
    ] + [
        # Each config of the broken protocol must fail the invariant it targets.
        {
            "name": "reaper_lease_bug_%s_test" % bug,
            "cfg": "reaper_lease_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 30,
        }
        for bug, invariant in [
            ("skip_checkout", "ReaperCanCheckout"),
            ("skip_release", "ReaperCanRelease"),
            ("bare_close", "IdleConnHoldsNoLock"),
            ("bare_close_stacked", "LockDepthAtMostOne"),
            ("bare_close_unacquirable", "LeaseAcquirableWhenUnowned"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "reaper_lease_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)

filegroup(
    name = "model_inputs",
    srcs = glob([
        "*.cfg",
        "*.tla",
    ]) + glob(
        [
            "*.json",
            "*.jsonl",
        ],
        allow_empty = True,
        exclude = ["tla-manifest.lock.json"],
    ) + ["//bazel/tla/packs:GoSqlAdvisoryLock.tla"],
    visibility = ["//projects/factory/connector/internal/reaper:__pkg__"],
)
