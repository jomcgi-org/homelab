load("//bazel/helm:defs.bzl", "argocd_app")

exports_files(
    ["application.yaml"],
    visibility = ["//projects/roam/broker/chart:__pkg__"],
)

argocd_app(
    name = "roam-broker",
    chart = "projects/roam/broker/chart",
    chart_files = "//projects/roam/broker/chart:chart",
    content_rules = True,  # keep
    generate_manifests = False,  # keep
    namespace = "roam-broker",
    release_name = "roam-broker",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/roam/broker/chart:values.yaml",
        "//projects/roam/broker/chart:image_values",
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
