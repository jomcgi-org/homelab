load("//bazel/helm:defs.bzl", "argocd_app")

argocd_app(
    name = "argocd",
    chart = "projects/home-cluster/platform/argocd/chart",
    chart_files = "//projects/home-cluster/platform/argocd/chart:chart",
    namespace = "argocd",
    release_name = "argocd",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/home-cluster/platform/argocd/chart:values.yaml",
        "//projects/home-cluster/platform/argocd/chart:values-factory.yaml",
    ],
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
