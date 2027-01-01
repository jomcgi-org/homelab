load("@rules_go//go:def.bzl", "go_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "priority_test",
    srcs = ["priority_test.py"],
    # The chart filegroups carry their own *_test.py files; run only this one.
    args = ["$(rootpath priority_test.py)"],
    data = [
        "priority-class.yaml",
        "//projects/factory/db/resources:cluster.yaml",
        "//projects/home-cluster/platform/authentik/chart",
        "//projects/home-cluster/platform/edge/chart",
        "//projects/home-cluster/platform/garage/resources:garage.yaml",
        "//projects/home-cluster/platform/onepassword/chart",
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
