load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

_ANCHORED_SRCS = [
    "//projects/factory/connector/dispatch:admission.go",
    "//projects/factory/connector/dispatch:admission_activation.go",
    "//projects/factory/connector/store:activation.go",
]

# invariant: HOME-1741-1
# TLC and everystate checks of dependency admission with Start on merge
# (README.md). The CI bound ends in seconds. Each broken protocol must fail
# its property; wait_activation is the behaviour before HOME-1741.
tla_spec_tests(
    name = "admission_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "admission.tla",
    tests = [
        {
            "name": "admission_test",
            "cfg": "admission.cfg",
        },
        # Non-vacuity: TLC must reach a run that started before an activation.
        {
            "name": "admission_witness_test",
            "cfg": "admission_witness.cfg",
            "expect": "fail",
            "invariant": "NoEarlyStart",
            "witness": True,
        },
    ] + [
        {
            "name": "admission_bug_%s_test" % bug,
            "cfg": "admission_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
        }
        for bug, invariant in [
            ("wait_activation", "StartResolves"),
            ("ignore_open_pr", "NoUnsafeStart"),
            ("ignore_human", "NoUnsafeStart"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "admission_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)
