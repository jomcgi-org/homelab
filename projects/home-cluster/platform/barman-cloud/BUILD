load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "render_test",
    srcs = ["render_test.py"],
    data = [
        "resources/kustomization.yaml",
        "resources/network-policy.yaml",
        "resources/upstream/barman-install.yaml",
        "@barman_cloud_release//file",
        "@multitool//tools/kustomize",
    ],
    env = {
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
        "RELEASE_MANIFEST": "$(rootpath @barman_cloud_release//file)",
    },
    deps = ["@pip//pyyaml"],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
