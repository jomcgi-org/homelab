load("//bazel/helm:defs.bzl", "argocd_app")

argocd_app(
    name = "factory-landing",
    chart = "projects/factory-landing/chart",
    chart_files = "//projects/factory-landing/chart:chart",
    content_rules = True,  # keep
    # The source chart intentionally refuses to render without a built image.
    # argocd_app's manual source-path renderer cannot resolve generated values.
    generate_manifests = False,  # keep
    namespace = "factory-landing",
    release_name = "factory-landing",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/factory-landing/chart:values.yaml",
        "//projects/factory-landing/chart:image_values",
    ],  # keep
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
        "namespace.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

exports_files(
    ["namespace.yaml"],
    visibility = ["//bazel/helm/content_rules:__pkg__"],
)

exports_files(
    ["application.yaml"],
    visibility = [
        "//projects/factory-landing/chart:__pkg__",
        "//projects/home-cluster/platform/network-policy:__pkg__",
    ],
)
