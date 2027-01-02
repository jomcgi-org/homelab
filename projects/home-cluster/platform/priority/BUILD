load("@rules_go//go:def.bzl", "go_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "priority_test",
    srcs = ["priority_test.py"],
    # The chart filegroups carry their own *_test.py files; run only this one.
    args = ["$(rootpath priority_test.py)"],
    data = [
        "priority-class.yaml",
        "//projects/factory/chart",
        "//projects/factory/db/resources:cluster.yaml",
        "//projects/factory/deploy:deploy_values",
        "//projects/home-cluster/platform/authentik/chart",
        "//projects/home-cluster/platform/edge/chart",
        "//projects/home-cluster/platform/garage/resources:garage.yaml",
        "//projects/home-cluster/platform/onepassword/chart",
        "//projects/home-cluster/platform/substrate/gvisor-fork:priority_pools",
        "@multitool//tools/helm",
    ],
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "priority-class.yaml",
        "session-mesh.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

py_test(
    name = "alert_signin_priority_test",
    srcs = ["alert_signin_priority_test.py"],
    args = ["$(rootpath alert_signin_priority_test.py)"],
    data = [
        "//projects:cnpg_resources",
        "//projects/home-cluster/platform/authentik/chart",
        "//projects/home-cluster/platform/onepassword/chart",
        "//projects/home-cluster/platform/prometheus/resources:kustomize_base",
        "//projects/home-cluster/platform/prometheus/resources/alert-relay/chart",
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

go_test(
    name = "priority_admission_test",
    size = "medium",
    srcs = ["admission_test.go"],
    data = [
        "session-mesh.yaml",
        "@envtest_1_37_0_linux_amd64//:assets",
        "@envtest_1_37_0_linux_amd64//:kube-apiserver",
    ],
    env = {"TEST_APISERVER": "$(rootpath @envtest_1_37_0_linux_amd64//:kube-apiserver)"},
    deps = [
        "@io_k8s_apimachinery//pkg/apis/meta/v1:meta",
        "@io_k8s_apimachinery//pkg/apis/meta/v1/unstructured",
        "@io_k8s_apimachinery//pkg/runtime/schema",
        "@io_k8s_apimachinery//pkg/util/yaml",
        "@io_k8s_client_go//dynamic",
        "@io_k8s_sigs_controller_runtime//pkg/envtest",
    ],
)

py_test(
    name = "workloads_test",
    srcs = ["workloads_test.py"],
    args = ["$(rootpath workloads_test.py)"],
    data = [
        "priority-class.yaml",
        "session-mesh.yaml",
        "//projects/ate-ci-runner-docs/chart",
        "//projects/capacity-forecast/chart",
        "//projects/clinical-calc/chart",
        "//projects/factory-landing/chart",
        "//projects/factory-public/chart",
        "//projects/factory-storyboard/chart",
        "//projects/factory/chart",
        "//projects/factory/db:drill_manifests",
        "//projects/factory/deploy:deploy_values",
        "//projects/factory/temporal-db:drill_manifests",
        "//projects/grimoire/campaign/chart",
        "//projects/grimoire/corpus/chart",
        "//projects/hikes/chart",
        "//projects/home-cluster/platform/argocd/healer/chart",
        "//projects/home-cluster/platform/barman-cloud:priority_manifests",
        "//projects/home-cluster/platform/cilium:factory_render_inputs",
        "//projects/home-cluster/platform/image-audit:platform_render_inputs",
        "//projects/home-cluster/platform/prometheus-adapter:priority_manifests",
        "//projects/home-cluster/platform/substrate/scaleset-bridge/deploy:priority_manifests",
        "//projects/home-manager/chart",
        "//projects/inference/chart",
        "//projects/jomcgi-site/chart",
        "//projects/personal-mcp/chart",
        "//projects/roam/broker/chart",
        "//projects/roam/chart",
        "//projects/scotland-connector/chart",
        "//projects/session-mesh/deploy:priority_manifests",
        "//projects/session-mesh/homelab/broker-meter/chart",
        "//projects/stars-forecast/chart",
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
