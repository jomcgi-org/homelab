load("//bazel/helm:defs.bzl", "argocd_app")
load("//bazel/tools/pytest:defs.bzl", "py_test")

argocd_app(
    name = "otel-collector",
    chart = "projects/home-cluster/platform/otel-collector/chart",
    chart_files = "//projects/home-cluster/platform/otel-collector/chart:chart",
    namespace = "otel-collector",
    release_name = "otel-collector",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/home-cluster/platform/otel-collector/chart:values.yaml",
        "//projects/home-cluster/platform/otel-collector/chart:values-factory.yaml",
    ],
)

exports_files(
    ["resources/network-policy.yaml"],
    visibility = ["//projects/home-cluster/platform/network-policy/tests:__pkg__"],
)

exports_files(
    ["application.yaml"],
    visibility = ["//projects/home-cluster/platform/image-audit:__pkg__"],
)

py_test(
    name = "ingress_test",
    srcs = ["ingress_test.py"],
    data = ["resources/network-policy.yaml"],
    deps = ["@pip//pyyaml"],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
