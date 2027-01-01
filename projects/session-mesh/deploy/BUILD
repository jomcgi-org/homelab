# gazelle:ignore

load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["application.yaml"],
    visibility = [
        "//bazel/helm/content_rules:__pkg__",
        "//projects/capacity-forecast/chart:__pkg__",
    ],
)

exports_files(
    ["resources/secrets.yaml"],
    visibility = ["//projects/factory/db:__pkg__"],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
        "//projects/session-mesh/homelab/ate-bridge/deploy:application.yaml",
        "//projects/session-mesh/homelab/ate-bridge/deploy:kustomization.yaml",
        "//projects/session-mesh/homelab/broker-meter/deploy:application.yaml",
        "//projects/session-mesh/homelab/broker-meter/deploy:kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

py_test(
    name = "deploy_test",
    srcs = ["deploy_test.py"],
    data = [
        "application.yaml",
        "kustomization.yaml",
        "onepassword/Chart.yaml",
        "onepassword/templates/onepassword.yaml",
        "onepassword/values.yaml",
        "resources/bridge-trust-sync.yaml",
        "resources/bridge_trust_sync.py",
        "resources/cgroup-collector.yaml",
        "resources/kustomization.yaml",
        "resources/network-policy.yaml",
        "resources/rbac.yaml",
        "resources/reference-grant.yaml",
        "resources/secret_init.py",
        "resources/secrets.yaml",
        "resources/tls.yaml",
        "//projects/home-cluster/platform/onepassword:admission.yaml",
        "//projects/session-mesh/homelab/ate-bridge/deploy:application.yaml",
        "//projects/session-mesh/homelab/broker-meter/deploy:application.yaml",
    ],
    deps = ["@pip//pyyaml"],
)

filegroup(
    name = "priority_manifests",
    srcs = glob(["resources/*"]),
    visibility = ["//projects/home-cluster/platform/priority:__pkg__"],
)
