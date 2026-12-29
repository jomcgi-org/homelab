load("//bazel/helm:defs.bzl", "argocd_app")

argocd_app(
    name = "clinical-calc",
    chart = "projects/clinical-calc/chart",
    chart_files = "//projects/clinical-calc/chart:chart",
    content_rules = True,  # keep
    # The source chart intentionally refuses to render without a built image.
    # argocd_app's manual source-path renderer cannot resolve generated values.
    generate_manifests = False,  # keep
    namespace = "clinical-calc",
    release_name = "clinical-calc",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/clinical-calc/chart:values.yaml",
        "//projects/clinical-calc/chart:image_values",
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

exports_files(
    ["application.yaml"],
    visibility = [
        "//projects/home-cluster/platform/network-policy:__pkg__",
    ],
)
