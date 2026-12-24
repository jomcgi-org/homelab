# gazelle:ignore

load("//bazel/helm:defs.bzl", "argocd_app")

exports_files(
    [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = [
        "//projects/session-mesh/deploy:__pkg__",
        "//projects/session-mesh/homelab/broker-meter/chart:__pkg__",
    ],
)

argocd_app(
    name = "session-mesh-broker-meter",
    chart = "projects/session-mesh/homelab/broker-meter/chart",
    chart_files = "//projects/session-mesh/homelab/broker-meter/chart:chart",
    content_rules = True,  # keep
    generate_manifests = False,  # keep
    namespace = "session-mesh",
    release_name = "broker-meter",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/session-mesh/homelab/broker-meter/chart:values.yaml",
        "//projects/session-mesh/homelab/broker-meter/chart:image_values",
    ],  # keep
)
