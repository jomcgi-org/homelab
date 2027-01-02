# The test target lists both sources; gazelle would add a binary for the
# script's __main__ block with no main attribute.
# gazelle:exclude check_image_digests.py

load("//bazel/tools/pytest:defs.bzl", "py_test")

filegroup(
    name = "platform_render_inputs",
    srcs = [
        "//projects/bosun/chart",
        "//projects/factory/db/resources:audit_manifests",
        "//projects/factory/db/resources:cluster.yaml",
        "//projects/factory/temporal-db/resources:audit_manifests",
        "//projects/grimoire/data/resources:database.yaml",
        "//projects/grimoire/data/resources:manifests",
        "//projects/grimoire/deploy:manifests",
        "//projects/hindsight-discord/resources:audit_manifests",
        "//projects/hindsight/resources:audit_manifests",
        "//projects/home-assistant/resources:audit_manifests",
        "//projects/home-cluster/platform:applications",
        "//projects/home-cluster/platform/argocd:application.yaml",
        "//projects/home-cluster/platform/argocd/chart",
        "//projects/home-cluster/platform/authentik:application.yaml",
        "//projects/home-cluster/platform/authentik/chart",
        "//projects/home-cluster/platform/authentik/resources:audit_manifests",
        "//projects/home-cluster/platform/backup-mirror:application.yaml",
        "//projects/home-cluster/platform/backup-mirror/chart",
        "//projects/home-cluster/platform/cert-manager:application.yaml",
        "//projects/home-cluster/platform/cert-manager/chart",
        "//projects/home-cluster/platform/cfgate/resources:audit_manifests",
        "//projects/home-cluster/platform/cloudnative-pg/resources:vendored_resources",
        "//projects/home-cluster/platform/edge:application.yaml",
        "//projects/home-cluster/platform/edge/chart",
        "//projects/home-cluster/platform/external-secrets:vendored_resources",
        "//projects/home-cluster/platform/factory-edge/resources:audit_manifests",
        "//projects/home-cluster/platform/garage/resources:audit_manifests",
        "//projects/home-cluster/platform/grafana/resources:audit_manifests",
        "//projects/home-cluster/platform/kargo:application.yaml",
        "//projects/home-cluster/platform/kargo/chart",
        "//projects/home-cluster/platform/nativelink/resources:audit_manifests",
        "//projects/home-cluster/platform/onepassword:application.yaml",
        "//projects/home-cluster/platform/onepassword/chart",
        "//projects/home-cluster/platform/otel-collector:application.yaml",
        "//projects/home-cluster/platform/otel-collector/chart",
        "//projects/home-cluster/platform/prometheus/resources:audit_manifests",
        "//projects/home-cluster/platform/prometheus/resources/alert-relay/chart",
        "//projects/home-cluster/platform/renovate:application.yaml",
        "//projects/home-cluster/platform/renovate/chart",
        "//projects/home-cluster/platform/substrate/egress-scan/chart",
        "//projects/home-cluster/platform/substrate/gvisor-fork:kustomize_inputs",
        "//projects/home-cluster/platform/substrate/resources:audit_manifests",
        "//projects/home-cluster/platform/t3-ate/chart",
        "//projects/home-cluster/platform/t3/resources:audit_manifests",
        "//projects/home-manager/data/resources:manifests",
        "//projects/live-app/chart",
    ],
    visibility = ["//projects/home-cluster/platform/priority:__pkg__"],
)

py_test(
    name = "platform_images_test",
    srcs = [
        "check_image_digests.py",  # keep: gazelle excludes the script
        "platform_images_test.py",
    ],
    # Collect only this file: the chart data carries other charts' tests.
    args = ["$(rootpath platform_images_test.py)"],
    data = [
        ":platform_render_inputs",
        "@multitool//tools/helm",
        "@multitool//tools/kustomize",
    ],
    env = {
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
