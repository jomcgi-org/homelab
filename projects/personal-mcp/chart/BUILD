load("//bazel/helm:defs.bzl", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

helm_chart(
    name = "chart",
    images = {
        "image": "//projects/personal-mcp/image:image.info",
    },
    # Strict digest validation needs the build-time image values below.
    lint = False,  # keep
    publish = True,
    visibility = ["//visibility:public"],
)

filegroup(
    name = "image_values",
    srcs = [":chart.images_values"],
    visibility = ["//projects/personal-mcp/deploy:__pkg__"],
)

py_test(
    name = "chart_test",
    srcs = ["chart_test.py"],
    data = [
        "Chart.yaml",
        "values.yaml",
        "//projects/bosun/deploy:deploy_values",
        "//projects/personal-mcp/deploy:application.yaml",
        "@multitool//tools/helm",
    ] + glob(["templates/**"]),
    env = {
        "APPLICATION_YAML": "$(rootpath //projects/personal-mcp/deploy:application.yaml)",
        "BOSUN_VALUES": "$(rootpath //projects/bosun/deploy:deploy_values)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = ["@pip//pyyaml"],
)
