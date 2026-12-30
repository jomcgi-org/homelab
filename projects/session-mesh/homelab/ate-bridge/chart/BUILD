# gazelle:ignore

load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/helm:defs.bzl", "helm_chart")

helm_chart(
    name = "chart",
    lint = False,  # keep
    publish = True,
    visibility = ["//visibility:public"],
)

sh_test(
    name = "chart_test",
    size = "small",
    srcs = ["chart_test.sh"],
    data = glob([
        "Chart.yaml",
        "templates/*",
        "values.yaml",
    ]) + [
        "//projects/session-mesh/homelab/ate-bridge/deploy:application.yaml",
        "@multitool//tools/helm",
        "@multitool//tools/yq",
    ],
    env = {
        "APPLICATION_YAML": "$(rootpath //projects/session-mesh/homelab/ate-bridge/deploy:application.yaml)",
        "CHART_YAML": "$(rootpath :Chart.yaml)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "YQ_BIN": "$(rootpath @multitool//tools/yq)",
    },
)
