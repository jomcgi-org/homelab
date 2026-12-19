load("//bazel/helm:defs.bzl", "argocd_app", "helm_admissibility_render")

filegroup(
    name = "deploy_values",
    srcs = ["values.yaml"],
    visibility = ["//projects/home-cluster/platform/substrate/scaleset-bridge/chart:__pkg__"],
)

helm_admissibility_render(
    name = "render_manifests",
    chart = "projects/home-cluster/platform/substrate/scaleset-bridge/chart",
    chart_files = "//projects/home-cluster/platform/substrate/scaleset-bridge/chart:chart",
    namespace = "ate-system",
    release_name = "bazel-scaleset",
    values_files = [
        ":deploy_values",
        "//projects/home-cluster/platform/substrate/scaleset-bridge/chart:image_values",
    ],
)

argocd_app(
    name = "bazel-scaleset",
    chart = "projects/home-cluster/platform/substrate/scaleset-bridge/chart",
    chart_files = "//projects/home-cluster/platform/substrate/scaleset-bridge/chart:chart",
    generate_manifests = False,
    namespace = "ate-system",
    release_name = "bazel-scaleset",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "values.yaml",
        "//projects/home-cluster/platform/substrate/scaleset-bridge/chart:image_values",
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
