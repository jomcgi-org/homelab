load("//bazel/helm:defs.bzl", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:exclude chart_test.py

helm_chart(
    name = "chart",
    homelab_values = "//projects/bosun/deploy:deploy_values",
    images = {
        "bridge.image": "//projects/factory/connector/image:image.info",
        "pages.gate.image": "//projects/factory/discord/gate:image.info",
        "render.image": "//projects/factory/discord/render:image.info",
    },
    lint = True,
    publish = True,
    visibility = ["//visibility:public"],
)

py_test(
    name = "chart_test",
    srcs = ["chart_test.py"],
    data = [
        "Chart.yaml",
        "values.yaml",
        "//projects/bosun/deploy:application.yaml",
        "//projects/bosun/deploy:deploy_values",
        "//projects/home-cluster/platform/substrate/gvisor-fork/factory-v2-provision:kustomize_inputs",
        "@multitool//tools/helm",
    ] + glob(["templates/**/*"]),
    env = {
        "APPLICATION_YAML": "$(rootpath //projects/bosun/deploy:application.yaml)",
        "DEPLOY_VALUES": "$(rootpath //projects/bosun/deploy:deploy_values)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
