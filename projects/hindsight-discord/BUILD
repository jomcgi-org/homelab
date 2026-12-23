# The rollout probe is streamed into the Hindsight image, which supplies its imports.
# gazelle:exclude validation/image_probe.py

load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "keys_test",
    srcs = ["keys_test.py"],
    data = [
        "BUILD",
        "application.yaml",
        "application-discord.yaml",
        "discord/kustomization.yaml",
        "discord/network-policy.yaml",
        "discord/secrets.yaml",
        "kustomization.yaml",
        "recovery/reembed-local.yaml",
        "validation/image_probe.py",
        "//projects/hindsight:recovery/reembed-local.yaml",
        "//projects/hindsight-discord/resources:keys_resources",
        "//projects/hindsight/resources:preflight.py",
        "@multitool//tools/kustomize",
    ],
    env = {"KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# Runs the deployed image with its manifest settings to check REST auth, the
# MCP recall binding, the LLM data policy and that no model call is traced.
# PR CI runs this as the image user, without external network.
py_test(
    name = "boundary_test",
    size = "large",
    srcs = ["boundary_test.py"],
    data = ["//projects/hindsight-discord/resources:keys_resources"],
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

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "application-discord.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
