load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "provisioning_test",
    srcs = ["provisioning_test.py"],
    data = [
        "application.yaml",
        "application-factory.yaml",
        "factory/secrets.yaml",
        "//projects/factory/temporal-db/resources:provisioning_resources",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "application-drill.yaml",
        "application-factory.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

py_test(
    name = "drill_test",
    srcs = ["drill_test.py"],
    data = glob(["drill/*"]) + [
        "application-drill.yaml",
        "//projects/factory/db:drill_manifests",
        "//projects/factory/temporal-db/resources:audit_manifests",
        "@multitool//tools/kustomize",
    ],
    env = {"KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "plugin_access_test",
    srcs = ["plugin_access_test.py"],
    data = [
        "//projects/factory/temporal-db/resources:audit_manifests",
        "@multitool//tools/kustomize",
    ],
    env = {"KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)"},
    deps = ["@pip//pyyaml"],
)

filegroup(
    name = "drill_manifests",
    srcs = glob(["drill/*"]),
    visibility = ["//projects/home-cluster/platform/priority:__pkg__"],
)
