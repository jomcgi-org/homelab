# gazelle:ignore

load("//bazel/helm:defs.bzl", "argocd_app")

exports_files(
    ["application.yaml"],
    visibility = ["//projects/session-mesh/chart:__pkg__"],
)

argocd_app(
    name = "session-mesh",
    chart = "projects/session-mesh/chart",
    chart_files = "//projects/session-mesh/chart:chart",
    content_rules = True,  # keep
    generate_manifests = False,  # keep
    namespace = "session-mesh",
    release_name = "session-mesh",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/session-mesh/chart:values.yaml",
        "//projects/session-mesh/chart:image_values",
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
