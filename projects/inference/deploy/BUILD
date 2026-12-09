load("//bazel/helm:defs.bzl", "argocd_app")

exports_files([
    "application.yaml",
    "kustomization.yaml",
])

argocd_app(
    name = "inference",
    chart = "projects/inference/chart",
    chart_files = "//projects/inference/chart:chart",
    content_rules = True,  # keep
    namespace = "inference",
    release_name = "inference",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/inference/chart:values.yaml",
    ],  # keep
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
