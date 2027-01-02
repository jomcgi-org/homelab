load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "policies_test",
    srcs = ["policies_test.py"],
    # The chart targets carry their own Python tests; collect only this file.
    args = ["$(rootpath policies_test.py)"],
    data = [
        "//projects/bosun/chart",
        "//projects/bosun/deploy:deploy_values",
        "//projects/capacity-forecast/chart",
        "//projects/factory/chart",
        "//projects/factory/db/resources:network-policy.yaml",
        "//projects/factory/deploy:deploy_values",
        "//projects/factory/temporal-db/resources:network-policy.yaml",
        "//projects/grimoire/data/resources:policy.yaml",
        "//projects/hindsight-discord/resources:network-policy.yaml",
        "//projects/hindsight/resources:network-policy.yaml",
        "//projects/home-cluster/platform/authentik/resources:network-policy.yaml",
        "//projects/home-cluster/platform/cert-manager/resources:network-policy.yaml",
        "//projects/home-cluster/platform/cfgate/resources:network-policy.yaml",
        "//projects/home-cluster/platform/cloudnative-pg/resources:network-policy.yaml",
        "//projects/home-cluster/platform/edge/chart",
        "//projects/home-cluster/platform/external-secrets/chart",
        "//projects/home-cluster/platform/garage/resources:network-policy.yaml",
        "//projects/home-cluster/platform/grafana/resources:network-policy.yaml",
        "//projects/home-cluster/platform/kargo/resources:network-policy.yaml",
        "//projects/home-cluster/platform/nativelink/resources:network-policy.yaml",
        "//projects/home-cluster/platform/network-policy:resources/argocd.yaml",
        "//projects/home-cluster/platform/network-policy:resources/kube-system.yaml",
        "//projects/home-cluster/platform/network-policy:resources/onepassword.yaml",
        "//projects/home-cluster/platform/otel-collector:resources/network-policy.yaml",
        "//projects/home-cluster/platform/prometheus-adapter:resources/network-policy.yaml",
        "//projects/home-cluster/platform/prometheus/resources:network-policy.yaml",
        "//projects/home-cluster/platform/substrate/resources:network-policy.yaml",
        "//projects/home-manager/data/resources:policy.yaml",
        "@multitool//tools/helm",
    ],
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "//projects/home-cluster/platform/network-policy:consumer_dns_inventory_lib",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "connect_ingress_test",
    srcs = ["connect_ingress_test.py"],
    data = [
        "//projects/home-cluster/platform:INVARIANTS.yaml",
        "//projects/home-cluster/platform/network-policy:resources/argocd.yaml",
        "//projects/home-cluster/platform/network-policy:resources/onepassword.yaml",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "kept_guards_test",
    srcs = ["kept_guards_test.py"],
    # The chart targets carry their own Python tests; collect only this file.
    args = ["$(rootpath kept_guards_test.py)"],
    data = [
        "//projects/factory/chart",
        "//projects/factory/deploy:deploy_values",
        "//projects/home-cluster/platform/argocd/chart",
        "//projects/home-cluster/platform/onepassword:factory_render_inputs",
        "//projects/home-cluster/platform/pod-host-access:policy_resources",
        "//projects/home-cluster/platform/substrate/gvisor-fork:kustomize_inputs",
        "//projects/home-cluster/platform/substrate/resources:audit_manifests",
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
