load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "rollout_test",
    srcs = ["rollout_test.py"],
    data = [
        ":kustomize_inputs",
        "//projects/home-cluster:README.md",
        "//projects/home-cluster/platform/grafana/resources:kustomization.yaml",
        "//projects/home-cluster/platform/grafana/resources:runbook_pages",
        "//projects/home-cluster/platform/prometheus/resources/alert-relay/chart",
        "//projects/home-cluster/platform/prometheus/resources/alert-relay/deploy:application.yaml",
        "@multitool//tools/helm",
        "@multitool//tools/kustomize",
    ],
    env = {
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

filegroup(
    name = "kustomize_inputs",
    srcs = [
        "alertmanager.yml",
        "kustomization.yaml",
        "//projects/home-cluster/platform/prometheus/resources:kustomize_base",
    ],
    visibility = ["//projects/factory/chart:__pkg__"],
)
