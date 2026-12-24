# gazelle:ignore

load("//bazel/helm:defs.bzl", "argocd_app")

exports_files(
    [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = [
        "//projects/session-mesh/deploy:__pkg__",
        "//projects/session-mesh/homelab/ate-bridge/chart:__pkg__",
    ],
)

argocd_app(
    name = "session-mesh-ate-bridge",
    chart = "projects/session-mesh/homelab/ate-bridge/chart",
    chart_files = "//projects/session-mesh/homelab/ate-bridge/chart:chart",
    content_rules = True,  # keep
    generate_manifests = False,  # keep
    namespace = "session-mesh",
    release_name = "ate-bridge",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/session-mesh/homelab/ate-bridge/chart:values.yaml",
        "//projects/session-mesh/homelab/ate-bridge/chart:image_values",
    ],  # keep
)
