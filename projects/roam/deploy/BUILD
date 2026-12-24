load("//bazel/helm:defs.bzl", "argocd_app")

exports_files(
    ["application.yaml"],
    visibility = ["//projects/roam/chart:__pkg__"],
)

argocd_app(
    name = "roam",
    chart = "projects/roam/chart",
    chart_files = "//projects/roam/chart:chart",
    content_rules = True,  # keep
    generate_manifests = False,  # keep
    namespace = "roam",
    release_name = "roam",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/roam/chart:values.yaml",
        "//projects/roam/chart:image_values",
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
