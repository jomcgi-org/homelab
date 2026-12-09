load("//bazel/helm:defs.bzl", "argocd_app", "helm_admissibility_render")

filegroup(
    name = "deploy_values",
    srcs = ["values.yaml"],
    visibility = ["//projects/home-cluster/platform/t3-ate/chart:__pkg__"],
)

helm_admissibility_render(
    name = "render_manifests",
    chart = "projects/home-cluster/platform/t3-ate/chart",
    chart_files = "//projects/home-cluster/platform/t3-ate/chart:chart",
    namespace = "t3-ate",
    release_name = "t3-ate",
    values_files = [
        ":deploy_values",
        "//projects/home-cluster/platform/t3-ate/chart:image_values",
    ],
)

argocd_app(
    name = "t3-ate",
    chart = "projects/home-cluster/platform/t3-ate/chart",
    chart_files = "//projects/home-cluster/platform/t3-ate/chart:chart",
    generate_manifests = False,
    namespace = "t3-ate",
    release_name = "t3-ate",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "values.yaml",
        "//projects/home-cluster/platform/t3-ate/chart:image_values",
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
