load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

_ANCHORED_SRCS = [
    "//projects/home-cluster/platform/t3-ate/acp:client.go",
    "//projects/home-cluster/platform/t3-ate/acp:server.go",
    "//projects/home-cluster/platform/t3-ate/acp:transport.go",
    "//projects/home-cluster/platform/t3-ate/acp:turn.go",
]

# TLC and everystate checks of the stdio transport of t3-ate-acp (README.md).
tla_spec_tests(
    name = "stdio_transport_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "stdio_transport.tla",
    tests = [
        {
            "name": "stdio_transport_test",
            "cfg": "stdio_transport.cfg",
            "size": "small",
            "stop_after": 30,
        },
        # Non-vacuity: TLC must reach an exit after a stop, with an outbox that nobody reads.
        {
            "name": "stdio_transport_witness_test",
            "cfg": "stdio_transport_witness.cfg",
            "expect": "fail",
            "invariant": "NoExitUnderPressure",
            "witness": True,
            "size": "small",
            "stop_after": 30,
        },
    ] + [
        # Each broken protocol must fail the invariant it targets.
        {
            "name": "stdio_transport_bug_%s_test" % bug,
            "cfg": "stdio_transport_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 30,
        }
        for bug, invariant in [
            ("bridge_call_on_reader", "ReaderNeverWaits"),
            ("reader_writes", "ReaderNeverWaits"),
            ("reply_to_notification", "OneReply"),
            ("cancel_misses_waiting_prompt", "StopEndsPrompt"),
            ("replies_overtake_updates", "NoLateUpdate"),
            ("eof_waits_for_turn", "ExitNeverWaits"),
            ("exit_waits_for_stdout", "ExitNeverWaits"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "stdio_transport_drift_test",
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
    ),
    visibility = ["//projects/home-cluster/platform/t3-ate/acp:__pkg__"],
)
