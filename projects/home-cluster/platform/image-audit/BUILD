# The test target lists both sources; gazelle would add a binary for the
# script's __main__ block with no main attribute.
# gazelle:exclude check_image_digests.py

load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "platform_images_test",
    srcs = [
        "check_image_digests.py",  # keep: gazelle excludes the script
        "platform_images_test.py",
    ],
    # Collect only this file: the chart data carries other charts' tests.
    args = ["$(rootpath platform_images_test.py)"],
    data = [
        "//projects/factory/db/resources:audit_manifests",
        "//projects/factory/db/resources:cluster.yaml",
        "//projects/factory/kagent-postgres/resources:audit_manifests",
        "//projects/factory/kagent-postgres/resources:cluster.yaml",
        "//projects/grimoire/data/resources:database.yaml",
        "//projects/grimoire/data/resources:manifests",
        "//projects/grimoire/deploy:manifests",
        "//projects/hindsight-discord/resources:audit_manifests",
        "//projects/hindsight/resources:audit_manifests",
        "//projects/home-assistant/resources:audit_manifests",
        "//projects/home-cluster/platform/argocd:application.yaml",
        "//projects/home-cluster/platform/argocd/chart",
        "//projects/home-cluster/platform/authentik:application.yaml",
        "//projects/home-cluster/platform/authentik/chart",
        "//projects/home-cluster/platform/authentik/resources:audit_manifests",
        "//projects/home-cluster/platform/cert-manager:application.yaml",
        "//projects/home-cluster/platform/cert-manager/chart",
        "//projects/home-cluster/platform/cfgate/resources:audit_manifests",
        "//projects/home-cluster/platform/edge:application.yaml",
        "//projects/home-cluster/platform/edge/chart",
        "//projects/home-cluster/platform/garage/resources:audit_manifests",
        "//projects/home-cluster/platform/grafana/resources:audit_manifests",
        "//projects/home-cluster/platform/kargo:application.yaml",
        "//projects/home-cluster/platform/kargo/chart",
        "//projects/home-cluster/platform/onepassword:application.yaml",
        "//projects/home-cluster/platform/onepassword/chart",
        "//projects/home-cluster/platform/otel-collector:application.yaml",
        "//projects/home-cluster/platform/otel-collector/chart",
        "//projects/home-cluster/platform/prometheus/resources:audit_manifests",
        "//projects/home-cluster/platform/renovate:application.yaml",
        "//projects/home-cluster/platform/renovate/chart",
        "//projects/home-cluster/platform/substrate/gvisor-fork:kustomize_inputs",
        "//projects/home-cluster/platform/substrate/resources:audit_manifests",
        "//projects/home-cluster/platform/t3/resources:audit_manifests",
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

py_test(
    name = "pod_image_digests_test",
    srcs = [
        "check_image_digests.py",  # keep: gazelle excludes the script
        "pod_image_digests_test.py",
    ],
    args = ["$(rootpath pod_image_digests_test.py)"],
    data = [
        "//projects/home-cluster/platform/cilium:image_audit_inputs",
        "//projects/home-cluster/platform/cloudnative-pg/resources/upstream:operator.yaml",
        "//projects/home-cluster/platform/external-secrets:resources/upstream/operator.yaml",
        "//projects/home-cluster/platform/external-secrets/chart",
        "@cilium_audit_chart//file",
        "@multitool//tools/helm",
    ],
    env = {
        "CILIUM_CHART": "$(rootpath @cilium_audit_chart//file)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",  # keep: imported by check_image_digests.py
    ],
)
