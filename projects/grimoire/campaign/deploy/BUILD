load("//bazel/helm:defs.bzl", "argocd_app")

argocd_app(
    name = "grimoire-campaign",
    chart = "projects/grimoire/campaign/chart",
    chart_files = "//projects/grimoire/campaign/chart:chart",
    content_rules = True,  # keep
    # argocd_app's manual source-path renderer cannot resolve generated values.
    generate_manifests = False,  # keep
    namespace = "grimoire",
    release_name = "grimoire-campaign",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/grimoire/campaign/chart:values.yaml",
        "//projects/grimoire/campaign/chart:image_values",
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
        "//projects/grimoire/campaign/chart:__pkg__",
        "//projects/home-cluster/platform/network-policy:__pkg__",
    ],
)
