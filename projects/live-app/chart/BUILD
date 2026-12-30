load("//bazel/helm:defs.bzl", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:exclude chart_test.py

helm_chart(
    name = "chart",
    images = {
        "stateProxy.image": "//projects/live-app/state-proxy/image:image.info",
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
        "//projects/live-app/deploy:application.yaml",
        "//projects/live-app/deploy:bosun-apps.yaml",
        "@multitool//tools/helm",
    ] + glob(["templates/**/*"]),
    env = {
        "APPLICATION_YAML": "$(rootpath //projects/live-app/deploy:application.yaml)",
        "BOSUN_APPS_YAML": "$(rootpath //projects/live-app/deploy:bosun-apps.yaml)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
