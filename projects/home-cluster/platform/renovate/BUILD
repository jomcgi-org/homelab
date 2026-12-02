load("//bazel/helm:defs.bzl", "argocd_app")

argocd_app(
    name = "renovate",
    chart = "projects/home-cluster/platform/renovate/chart",
    chart_files = "//projects/home-cluster/platform/renovate/chart:chart",
    namespace = "renovate",
    release_name = "renovate",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/home-cluster/platform/renovate/chart:values.yaml",
        "//projects/home-cluster/platform/renovate/chart:values-factory.yaml",
    ],
)

filegroup(
    name = "manifests",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
        "resources/kustomization.yaml",
        "resources/network-policy.yaml",
    ],
    visibility = ["//projects/home-cluster/platform/renovate/chart:__pkg__"],
)

exports_files(
    ["application.yaml"],
    visibility = ["//projects/home-cluster/platform/image-audit:__pkg__"],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
