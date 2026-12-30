load("//bazel/helm:defs.bzl", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

helm_chart(
    name = "chart",
    publish = True,
    visibility = ["//visibility:public"],
)

py_test(
    name = "recommender_test",
    srcs = ["recommender_test.py"],
    data = [
        ":chart",
        # Each recommender.workloads source in values.yaml.
        "//projects/factory/chart:values.yaml",
        "//projects/factory/deploy:deploy_values",
        "//projects/grimoire/campaign/chart:values.yaml",
        "//projects/hindsight-discord/resources:hindsight.yaml",
        "//projects/hindsight/resources:hindsight.yaml",
        "//projects/home-assistant/resources:home-assistant.yaml",
        "//projects/home-cluster/platform/authentik/chart:values-factory.yaml",
        "//projects/home-cluster/platform/garage/resources:garage.yaml",
        "//projects/home-cluster/platform/grafana/resources:grafana.yaml",
        "//projects/home-cluster/platform/prometheus/resources:kube-state-metrics.yaml",
        "//projects/home-cluster/platform/prometheus/resources:prometheus.yaml",
        "//projects/scotland-connector/chart:values.yaml",
        "//projects/session-mesh/deploy:application.yaml",
        "@multitool//tools/helm",
        "@promtool_3_15_1_linux_amd64//:binary",
    ],
    env = {
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "PROMTOOL": "$(rootpath @promtool_3_15_1_linux_amd64//:binary)",
    },
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
