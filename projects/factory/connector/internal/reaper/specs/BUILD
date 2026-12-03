load("//bazel/tla:lint.bzl", "tla_spec_tests")

# invariant: HOME-1457-2
# TLC and everystate checks of the worker reaper's lease (README.md). Each
# config ends in about one second. One list declares the tlc_test targets
# and feeds reaper_lease_lint_test (//bazel/tla:lint_spec.py).
tla_spec_tests(
    name = "reaper_lease_lint_test",
    anchored_srcs = ["//projects/factory/connector/internal/reaper:lease.go"],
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
            ("bare_close", "IdleConnHoldsNoLock"),
            ("bare_close_stacked", "LockDepthAtMostOne"),
            ("bare_close_unacquirable", "LeaseAcquirableWhenUnowned"),
        ]
    ],
)
