exports_files(
    ["INVARIANTS.yaml"],
    visibility = [
        "//projects:__pkg__",
        "//projects/factory/preflight:__pkg__",
        "//projects/home-cluster/platform/network-policy/tests:__pkg__",
    ],
)

exports_files(
    [
        "cfgate/application.yaml",
        "cfgate/kustomization.yaml",
        "edge-admission/application.yaml",
        "edge-admission/kustomization.yaml",
        "edge-tunnel/application.yaml",
        "edge-tunnel/kustomization.yaml",
        "factory-edge/application.yaml",
        "factory-edge/kustomization.yaml",
        "garage/application.yaml",
        "garage/kustomization.yaml",
        "grafana/application.yaml",
        "grafana/kustomization.yaml",
        "kube-system-defaults/application.yaml",
        "kube-system-defaults/kustomization.yaml",
        "nativelink/application.yaml",
        "nativelink/kustomization.yaml",
        "prometheus/kustomization.yaml",
        "runtimeclasses/application.yaml",
        "runtimeclasses/kustomization.yaml",
        "substrate/kustomization.yaml",
        "t3/application.yaml",
        "t3/kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

exports_files(
    ["kustomization.yaml"],
    visibility = [
        "//projects:__pkg__",
        "//projects/home-cluster/platform/onepassword:__pkg__",
    ],
)

exports_files(
    ["apps-project.yaml"],
    visibility = [
        "//bazel/helm/content_rules:__pkg__",
        "//projects:__pkg__",
    ],
)

# The image audit checks that it covers each of these Applications.
filegroup(
    name = "applications",
    srcs = ["kustomization.yaml"],
    visibility = ["//projects/home-cluster/platform/image-audit:__pkg__"],
)
