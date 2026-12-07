load("//bazel/helm:defs.bzl", "helm_chart", "helm_lint_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# Release CI publishes this chart with the healer image digest, and writes
# the version back to ../deploy/application.yaml. No values file pins it.
helm_chart(
    name = "chart",
    images = {"image": "//projects/home-cluster/platform/argocd/healer:image.info"},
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
    visibility = ["//projects/home-cluster/platform/argocd/healer/deploy:__pkg__"],
)

py_test(
    name = "healer_chart_test",
    srcs = ["healer_chart_test.py"],
    data = [
        ":chart",
        "//projects/home-cluster/platform/onepassword:admission.yaml",
        "@multitool//tools/helm",
    ],
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
