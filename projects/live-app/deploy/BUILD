load("//bazel/helm:defs.bzl", "argocd_app")

exports_files(
    [
        "application.yaml",
        "bosun-apps.yaml",
    ],
    visibility = ["//projects/live-app/chart:__pkg__"],
)

argocd_app(
    name = "live-app",
    chart = "projects/live-app/chart",
    chart_files = "//projects/live-app/chart:chart",
    generate_manifests = False,
    namespace = "live-apps",
    release_name = "live-app",
    tags = [
        "helm",
        "template",
    ],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "bosun-apps.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
