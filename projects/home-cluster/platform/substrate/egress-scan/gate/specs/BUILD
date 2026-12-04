load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

# The Go package that tla-manifest.toml anchors.
_ANCHORED_SRCS = ["//projects/home-cluster/platform/substrate/egress-scan/gate:tla_anchored_srcs"]

# invariant: HOME-1457-1
# TLC and everystate checks of the engine gate's orphan sweep (README.md).
# Each config ends in about one second. One list declares the tlc_test
# targets and feeds pool_sweep_lint_test (//bazel/tla:lint_spec.py).
tla_spec_tests(
    name = "pool_sweep_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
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
            ("skip_prune", "SweepCanAdvance"),
            ("skip_list", "SweepCanAdvance"),
            ("skip_create", "SweepCanAdvance"),
            ("prune_without_grace", "NoLostChild"),
            ("prune_without_grace_swept", "NoFreshChildDoomed"),
            ("short_grace", "NoLostChild"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "pool_sweep_drift_test",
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
    ) + ["//bazel/tla/packs:SubstratePool.tla"],
    visibility = ["//projects/home-cluster/platform/substrate/egress-scan/gate:__pkg__"],
)
