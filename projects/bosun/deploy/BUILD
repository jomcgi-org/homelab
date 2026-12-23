load("//bazel/helm:defs.bzl", "argocd_app")

filegroup(
    name = "deploy_values",
    srcs = ["values.yaml"],
    visibility = [
        "//projects/bosun/chart:__pkg__",
        "//projects/factory/db:__pkg__",
        "//projects/home-cluster/platform/authentik/chart:__pkg__",
        "//projects/home-cluster/platform/network-policy/tests:__pkg__",
        "//projects/personal-mcp/chart:__pkg__",
    ],
)

exports_files(
    ["application.yaml"],
    visibility = ["//projects/bosun/chart:__pkg__"],
)

argocd_app(
    name = "bosun",
    chart = "projects/bosun/chart",
    chart_files = "//projects/bosun/chart:chart",
    generate_manifests = False,
    namespace = "factory-discord",
    release_name = "bosun",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "values.yaml",
    ],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
