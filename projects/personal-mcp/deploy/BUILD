load("//bazel/helm:defs.bzl", "argocd_app")

exports_files(
    ["application.yaml"],
    visibility = ["//projects/personal-mcp/chart:__pkg__"],
)

argocd_app(
    name = "personal-mcp",
    chart = "projects/personal-mcp/chart",
    chart_files = "//projects/personal-mcp/chart:chart",
    content_rules = True,  # keep
    generate_manifests = False,  # keep
    namespace = "personal-mcp",
    release_name = "personal-mcp",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/personal-mcp/chart:values.yaml",
        "//projects/personal-mcp/chart:image_values",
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
