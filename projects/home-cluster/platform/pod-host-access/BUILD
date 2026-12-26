load("@rules_go//go:def.bzl", "go_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "host_access_test",
    srcs = ["host_access_test.py"],
    data = glob(["resources/*.yaml"]) + ["@multitool//tools/kustomize"],
    env = {"KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)"},
    deps = ["@pip//pyyaml"],
)

py_test(
    name = "admission_validations_test",
    srcs = ["admission_validations_test.py"],
    data = ["resources/policies.yaml"],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# Sends pods through the policies on a private API server.
go_test(
    name = "pod-host-access_test",
    size = "medium",
    srcs = ["admission_test.go"],
    data = glob(["resources/*.yaml"]) + [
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
        "@io_k8s_client_go//rest",
        "@io_k8s_sigs_controller_runtime//pkg/envtest",
    ],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

filegroup(
    name = "policy_resources",
    srcs = glob(["resources/*.yaml"]),
    visibility = ["//projects/home-cluster/platform/network-policy/tests:__pkg__"],
)
