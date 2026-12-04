load("@rules_go//go:def.bzl", "go_test")

go_test(
    name = "admission_test",
    size = "large",
    srcs = ["admission_test.go"],
    data = [
        "//projects/home-cluster/platform/substrate/resources:kagent-identity-guard.yaml",
        "@envtest_1_37_0_linux_amd64//:assets",
        "@envtest_1_37_0_linux_amd64//:kube-apiserver",
    ],
    env = {
        "GUARD": "$(rootpath //projects/home-cluster/platform/substrate/resources:kagent-identity-guard.yaml)",
        "TEST_APISERVER": "$(rootpath @envtest_1_37_0_linux_amd64//:kube-apiserver)",
    },
    deps = [
        "@io_k8s_client_go//tools/clientcmd",
        "@io_k8s_client_go//tools/clientcmd/api",
        "@io_k8s_sigs_controller_runtime//pkg/envtest",
    ],
)
