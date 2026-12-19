load("//bazel/helm:defs.bzl", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

helm_chart(
    name = "chart",
    visibility = ["//visibility:public"],
)

py_test(
    name = "backup_mirror_test",
    srcs = ["backup_mirror_test.py"],
    args = ["$(rootpath backup_mirror_test.py)"],
    data = [
        ":chart",
        "//projects/home-cluster/platform/backup-mirror:manifests",
        "//projects/home-cluster/platform/garage/resources:backup_resources",
        "//projects/home-cluster/platform/onepassword:admission.yaml",
        "@multitool//tools/helm",
    ],
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
