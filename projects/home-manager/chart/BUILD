load("//bazel/helm:defs.bzl", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

helm_chart(
    name = "chart",
    images = {
        "image": "//projects/home-manager/image:image.info",
    },
    lint = False,  # keep
    publish = True,
    visibility = ["//visibility:public"],
)

filegroup(
    name = "image_values",
    srcs = [":chart.images_values"],
    visibility = ["//projects/home-manager/deploy:__pkg__"],
)

py_test(
    name = "chart_test",
    srcs = ["chart_test.py"],
    data = [
        "Chart.yaml",
        "values.yaml",
        "//projects/home-manager/deploy:application.yaml",
        "@multitool//tools/helm",
    ] + glob(["templates/**"]),
    env = {
        "APPLICATION_YAML": "$(rootpath //projects/home-manager/deploy:application.yaml)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
