load("//bazel/helm:defs.bzl", "argocd_app")

exports_files(
    ["application.yaml"],
    visibility = ["//projects/home-manager/chart:__pkg__"],
)

argocd_app(
    name = "home-manager",
    chart = "projects/home-manager/chart",
    chart_files = "//projects/home-manager/chart:chart",
    content_rules = True,  # keep
    generate_manifests = False,  # keep
    namespace = "home-manager",
    release_name = "home-manager",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/home-manager/chart:values.yaml",
        "//projects/home-manager/chart:image_values",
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
