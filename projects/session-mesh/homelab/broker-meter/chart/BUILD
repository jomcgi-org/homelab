# gazelle:ignore

load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/helm:defs.bzl", "helm_chart")

helm_chart(
    name = "chart",
    images = {"image": "//projects/session-mesh/homelab/broker-meter/image:image.info"},
    lint = False,  # keep
    publish = True,
    visibility = ["//visibility:public"],
)

filegroup(
    name = "image_values",
    srcs = [":chart.images_values"],
    visibility = ["//projects/session-mesh/homelab/broker-meter/deploy:__pkg__"],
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
        "//projects/session-mesh/homelab/broker-meter/deploy:application.yaml",
        "@multitool//tools/helm",
        "@multitool//tools/yq",
    ],
    env = {
        "APPLICATION_YAML": "$(rootpath //projects/session-mesh/homelab/broker-meter/deploy:application.yaml)",
        "CHART_YAML": "$(rootpath :Chart.yaml)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "YQ_BIN": "$(rootpath @multitool//tools/yq)",
    },
)
