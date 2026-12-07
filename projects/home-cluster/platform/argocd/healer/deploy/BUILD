load("//bazel/helm:defs.bzl", "helm_admissibility_render")

helm_admissibility_render(
    name = "render_manifests",
    chart = "projects/home-cluster/platform/argocd/healer/chart",
    chart_files = "//projects/home-cluster/platform/argocd/healer/chart:chart",
    namespace = "argocd",
    release_name = "argocd-healer",
    values_files = ["//projects/home-cluster/platform/argocd/healer/chart:image_values"],
)

exports_files(["application.yaml"])
