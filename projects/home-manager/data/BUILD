load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["application.yaml"],
    visibility = ["//bazel/helm/content_rules:__pkg__"],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

py_test(
    name = "provisioning_test",
    srcs = ["provisioning_test.py"],
    data = [
        ":factory_render_inputs",
        "//projects/home-cluster/platform/garage/resources:backup_resources",
        "//projects/home-manager/data/resources:manifests",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
