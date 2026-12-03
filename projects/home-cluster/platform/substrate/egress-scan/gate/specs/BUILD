load("//bazel/tla:lint.bzl", "tla_spec_tests")

# invariant: HOME-1457-1
# TLC and everystate checks of the engine gate's orphan sweep (README.md).
# Each config ends in about one second. One list declares the tlc_test
# targets and feeds pool_sweep_lint_test (//bazel/tla:lint_spec.py).
tla_spec_tests(
    name = "pool_sweep_lint_test",
    anchored_srcs = [
        "//projects/home-cluster/platform/substrate/egress-scan/gate:config.go",
        "//projects/home-cluster/platform/substrate/egress-scan/gate:pool.go",
    ],
    manifest = "tla-manifest.toml",
    modules = ["//bazel/tla/packs:SubstratePool.tla"],
    spec = "pool_sweep.tla",
    tests = [
        {
            "name": "pool_sweep_test",
            "cfg": "pool_sweep.cfg",
            "size": "small",
            "stop_after": 30,
        },
        # Non-vacuity: TLC must reach a delete of a child past its grace window.
        {
            "name": "pool_sweep_witness_test",
            "cfg": "pool_sweep_witness.cfg",
            "expect": "fail",
            "invariant": "NoOldChildDoomed",
            "witness": True,
            "size": "small",
            "stop_after": 30,
        },
    ] + [
        # Each broken protocol must fail the invariant it targets.
        {
            "name": "pool_sweep_bug_%s_test" % bug,
            "cfg": "pool_sweep_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 30,
        }
        for bug, invariant in [
            ("prune_without_grace", "NoLostChild"),
            ("prune_without_grace_swept", "NoFreshChildDoomed"),
            ("short_grace", "NoLostChild"),
        ]
    ],
)
