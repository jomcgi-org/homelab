load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "provisioning_test",
    srcs = ["provisioning_test.py"],
    data = [
        "discord/secrets.yaml",
        "factory/secrets.yaml",
        "//projects/bosun/deploy:deploy_values",
        "//projects/factory/db/resources:provisioning_resources",
        "//projects/factory/deploy:deploy_values",
        "//projects/hindsight-discord/resources:secrets.yaml",
        "//projects/hindsight/resources:secrets.yaml",
        "//projects/session-mesh/deploy:resources/secrets.yaml",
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
        "application-discord.yaml",
        "application-drill.yaml",
        "application-factory.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

# The drill of temporal-db is an overlay of this one.
filegroup(
    name = "drill_manifests",
    srcs = glob(["drill/*"]),
    visibility = [
        "//projects/factory/temporal-db:__pkg__",
        "//projects/home-cluster/platform/priority:__pkg__",
    ],
)

py_test(
    name = "drill_test",
    srcs = ["drill_test.py"],
    data = glob(["drill/*"]),
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "drill_recovery_test",
    size = "medium",
    srcs = ["drill_recovery_test.py"],
    data = glob(["drill/*"]) + ["@postgres_test//:postgres"],
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "plugin_access_test",
    srcs = ["plugin_access_test.py"],
    data = glob(["drill/*"]) + [
        "//projects/factory/db/resources:audit_manifests",
        "@multitool//tools/kustomize",
    ],
    env = {"KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
