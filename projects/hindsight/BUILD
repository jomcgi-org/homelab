load("//bazel/tools/pytest:defs.bzl", "py_test")

# hindsight-discord has the same Job in its namespace; its keys_test compares
# the two.
exports_files(
    ["recovery/reembed-local.yaml"],
    visibility = ["//projects/hindsight-discord:__pkg__"],
)

py_test(
    name = "keys_test",
    srcs = ["keys_test.py"],
    data = [
        "BUILD",
        "agents/kustomization.yaml",
        "agents/secrets.yaml",
        "kustomization.yaml",
        "recovery/reembed-local.yaml",
        "//projects/hindsight/resources:keys_resources",
        "@multitool//tools/kustomize",
    ],
    env = {"KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# Starts the deployed Hindsight image's server with resources/hindsight.yaml's
# settings and checks that each MCP token reaches only its own tools and never
# REST, and that no model call is traced. It also creates a bank under
# resources/bank-template.json and runs Hindsight's scope code on it (HOME-183). BuildBuddy runs it inside that image, as its
# non-root user (Postgres refuses root), with no network.
py_test(
    name = "boundary_test",
    size = "large",
    srcs = ["boundary_test.py"],
    data = ["//projects/hindsight/resources:keys_resources"],
    exec_properties = {
        # Keep equal to resources/hindsight.yaml's image.
        "test.container-image": "docker://ghcr.io/vectorize-io/hindsight-api@sha256:662109ece429871a81e036427fb93fbb09ba9dc4b01d320d356f114c0e1aedd8",
        "test.nonroot-workspace": "true",
        "test.EstimatedMemory": "4GB",
        "test.EstimatedCPU": "2",
    },
    # Custom container-image is not offered by the single-image NativeLink worker pool.
    tags = ["no-nativelink"],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# Runs README.md "Models and rollback" on memories with 1,024-dimensional
# vectors from a local stub: the recovery Job's re-embed to the image's local
# model, servers and preflights with the break-glass patches, and the way back.
# Same image and runner as boundary_test, with no network.
py_test(
    name = "rollback_test",
    size = "large",
    srcs = ["rollback_test.py"],
    data = [
        "recovery/reembed-local.yaml",
        "//projects/hindsight/resources:keys_resources",
    ],
    exec_properties = {
        # Keep equal to resources/hindsight.yaml's image.
        "test.container-image": "docker://ghcr.io/vectorize-io/hindsight-api@sha256:662109ece429871a81e036427fb93fbb09ba9dc4b01d320d356f114c0e1aedd8",
        "test.nonroot-workspace": "true",
        "test.EstimatedMemory": "4GB",
        "test.EstimatedCPU": "2",
    },
    # Custom container-image is not offered by the single-image NativeLink worker pool.
    tags = ["no-nativelink"],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# Renders both Hindsight projects with and without the break-glass patches.
py_test(
    name = "recovery_test",
    srcs = ["recovery_test.py"],
    data = [
        "//projects/hindsight-discord/resources:keys_resources",
        "//projects/hindsight/resources:keys_resources",
        "@multitool//tools/kustomize",
    ],
    env = {"KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "application-agents.yaml",
        "auditor-namespace.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
