load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["application.yaml"],
    visibility = ["//bazel/helm/content_rules:__pkg__"],
)

py_test(
    name = "provisioning_test",
    srcs = ["provisioning_test.py"],
    data = [
        "//projects/grimoire/data/resources:manifests",
        "//projects/grimoire/deploy:manifests",
        "//projects/home-cluster/platform/garage/resources:backup_resources",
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
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
