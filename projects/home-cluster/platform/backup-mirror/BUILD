load("//bazel/helm:defs.bzl", "argocd_app")

argocd_app(
    name = "backup-mirror",
    chart = "projects/home-cluster/platform/backup-mirror/chart",
    chart_files = "//projects/home-cluster/platform/backup-mirror/chart:chart",
    namespace = "backup-mirror",
    release_name = "backup-mirror",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/home-cluster/platform/backup-mirror/chart:values.yaml",
    ],
)

exports_files(
    ["application.yaml"],
    visibility = ["//projects/home-cluster/platform/image-audit:__pkg__"],
)

filegroup(
    name = "manifests",
    srcs = [
        "README.md",
        "application.yaml",
        "kustomization.yaml",
        "offsite.sh",
    ],
    visibility = ["//projects/home-cluster/platform/backup-mirror/chart:__pkg__"],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
