load("//bazel/helm:defs.bzl", "helm_chart", "helm_lint_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

helm_chart(
    name = "chart",
    images = {"image": "//projects/factory-storyboard:image.info"},
    # Strict digest validation needs the build-time image values below.
    lint = False,  # keep
    publish = True,
    visibility = ["//visibility:public"],
)

helm_lint_test(
    name = "lint_test",
    extra_values = [":chart.images_values"],
    tags = [
        "chart",
        "lint",
    ],
)

filegroup(
    name = "image_values",
    srcs = [":chart.images_values"],
    visibility = ["//projects/factory-storyboard/deploy:__pkg__"],
)

py_test(
    name = "scheduled_test",
    srcs = ["scheduled_test.py"],
    data = [
        ":chart",
        "//projects/factory-storyboard/deploy:application.yaml",
        "@multitool//tools/helm",
    ],
    env = {
        "APPLICATION_YAML": "$(rootpath //projects/factory-storyboard/deploy:application.yaml)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = ["@pip//pyyaml"],
)
