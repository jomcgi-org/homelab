load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

_ANCHORED_SRCS = [
    "//projects/shared/go/tokenbroker/broker:broker.go",
    "//projects/shared/go/tokenbroker/provider/codexchatgpt:adapter.go",
    "//projects/shared/go/tokenbroker/store:secret.go",
]

# TLC and everystate checks of the OAuth grant lifecycle (README.md).
tla_spec_tests(
    name = "grant_lifecycle_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "grant_lifecycle.tla",
    tests = [
        {
            "name": "grant_lifecycle_test",
            "cfg": "grant_lifecycle.cfg",
            "size": "small",
            "stop_after": 30,
        },
        # Non-vacuity: TLC must reach a rotation of a new login while a broker
        # still writes a rotation of the login before it.
        {
            "name": "grant_lifecycle_witness_test",
            "cfg": "grant_lifecycle_witness.cfg",
            "expect": "fail",
            "invariant": "NoRecoveryAfterLogin",
            "witness": True,
            "size": "small",
            "stop_after": 30,
        },
    ] + [
        # Each broken protocol must fail the invariant it targets.
        {
            "name": "grant_lifecycle_bug_%s_test" % bug,
            "cfg": "grant_lifecycle_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 30,
        }
        for bug, invariant in [
            ("blind_write", "StoredNeverGoesBack"),
            ("drop_unsaved", "LiveTokenIsKept"),
            ("latched_login", "RefusalEnds"),
            ("late_reader", "NoWastedRotation"),
            ("login_not_retried", "LoginEnds"),
            ("no_writer", "RotationIsWritten"),
            ("remembered_token", "NoTokenOfReplacedLogin"),
            ("rotate_unsaved", "SpendsOnlyStoredTokens"),
            ("rotate_winner", "NoWastedRotation"),
            ("wedged_flight", "FlightEnds"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "grant_lifecycle_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)
