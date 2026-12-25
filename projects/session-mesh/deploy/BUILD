# gazelle:ignore

load("//bazel/helm:defs.bzl", "argocd_app")
load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["application.yaml"],
    visibility = ["//projects/session-mesh/chart:__pkg__"],
)

exports_files(
    ["resources/secrets.yaml"],
    visibility = ["//projects/factory/db:__pkg__"],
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
        "//projects/session-mesh/homelab/ate-bridge/deploy:application.yaml",
        "//projects/session-mesh/homelab/ate-bridge/deploy:kustomization.yaml",
        "//projects/session-mesh/homelab/broker-meter/deploy:application.yaml",
        "//projects/session-mesh/homelab/broker-meter/deploy:kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

py_test(
    name = "deploy_test",
    srcs = ["deploy_test.py"],
    data = [
        "application.yaml",
        "kustomization.yaml",
        "onepassword/Chart.yaml",
        "onepassword/templates/onepassword.yaml",
        "onepassword/values.yaml",
        "resources/bridge-trust-sync.yaml",
        "resources/bridge_trust_sync.py",
        "resources/kustomization.yaml",
        "resources/network-policy.yaml",
        "resources/rbac.yaml",
        "resources/reference-grant.yaml",
        "resources/secret_init.py",
        "resources/secrets.yaml",
        "resources/tls.yaml",
        "//projects/home-cluster/platform/onepassword:admission.yaml",
        "//projects/session-mesh/homelab/ate-bridge/deploy:application.yaml",
        "//projects/session-mesh/homelab/broker-meter/deploy:application.yaml",
    ],
    deps = ["@pip//pyyaml"],
)
