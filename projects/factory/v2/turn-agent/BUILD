load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

# Pure static Linux Go binary shared across both Alpine/Wolfi Codex and
# Debian/glibc Claude v2 seed images.
# gazelle:ignore

go_library(
    name = "turn-agent_lib",
    srcs = [
        "client.go",
        "evaluate.go",
        "history.go",
        "holdout.go",
        "inbox.go",
        "isolate.go",
        "main.go",
        "mesh.go",
        "prebundle.go",
        "replay.go",
        "resident.go",
        "runner.go",
        "seed.go",
        "session.go",
        "t3mcp.go",
        "types.go",
        "validator.go",
        "workspace.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/turn-agent",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/v2/artifacts/wake",
        "//projects/factory/v2/evaluation",
    ],
)

go_binary(
    name = "turn-agent",
    embed = [":turn-agent_lib"],
    pure = "on",
    visibility = ["//projects/factory/v2:__subpackages__"],
)

TURN_AGENT_TEST_SRCS = [
    "client_test.go",
    "evaluate_test.go",
    "history_test.go",
    "holdout_test.go",
    "isolate_test.go",
    "mesh_test.go",
    "prebundle_test.go",
    "replay_test.go",
    "resident_test.go",
    "review_workspace_test.go",
    "t3mcp_test.go",
    "turn_agent_test.go",
    "validator_test.go",
]

# Tests that create Linux user/mount/PID/network namespaces fail with EPERM on
# NativeLink worker pods (which drop unprivileged CLONE_NEWUSER). Run them in
# turn-agent_isolate_test on BuildBuddy RBE (and in buildbuddy.yaml before image
# publish) while keeping every other turn-agent test on NativeLink PR checks.
ISOLATE_TEST_PATTERN = "^(TestIsolated.*|TestIncompleteSandboxIsAnError|TestEvaluateInSandbox|TestEvaluatorTurn|TestReplaySandbox.*)$$"

go_test(
    name = "turn-agent_test",
    srcs = TURN_AGENT_TEST_SRCS,
    args = ["-test.skip=" + ISOLATE_TEST_PATTERN],
    embed = [":turn-agent_lib"],
    deps = [
        "//projects/factory/v2/artifacts/wake",
        "//projects/factory/v2/evaluation",
    ],
)

go_test(
    name = "turn-agent_isolate_test",
    srcs = TURN_AGENT_TEST_SRCS,
    args = ["-test.run=" + ISOLATE_TEST_PATTERN],
    embed = [":turn-agent_lib"],
    tags = ["no-nativelink"],
    deps = [
        "//projects/factory/v2/artifacts/wake",
        "//projects/factory/v2/evaluation",
    ],
)

tar(
    name = "layer",
    srcs = [":turn-agent"],
    mtree = [
        "./usr/local/bin/turn-agent type=file mode=0755 content=$(execpath :turn-agent) uid=0 gid=0 time=1672560000",
    ],
    visibility = ["//projects/factory/v2/seeds:__subpackages__"],
)
