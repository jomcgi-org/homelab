load("//bazel/helm:defs.bzl", "helm_chart", "helm_lint_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

helm_chart(
    name = "chart",
    images = {"image": "//projects/capacity-forecast:image.info"},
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

py_test(
    name = "recommender_test",
    srcs = ["recommender_test.py"],
    data = [
        ":chart",
        # Each recommender.workloads source in values.yaml.
        "//projects/hindsight/resources:hindsight.yaml",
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

filegroup(
    name = "image_values",
    srcs = [":chart.images_values"],
    visibility = ["//projects/capacity-forecast/deploy:__pkg__"],
)

exports_files(
    ["templates/worker.yaml"],
    visibility = ["//projects/home-cluster/platform/onepassword:__pkg__"],
)
