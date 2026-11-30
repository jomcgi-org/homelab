load("//bazel/helm:defs.bzl", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

helm_chart(
    name = "chart",
    visibility = ["//visibility:public"],
)

py_test(
    name = "external_secrets_test",
    srcs = ["external_secrets_test.py"],
    data = [
        ":chart",
        "//projects/home-cluster/platform/external-secrets:application.yaml",
        "//projects/home-cluster/platform/external-secrets:values.yaml",
        "//projects/home-cluster/platform/network-policy:resources/argocd.yaml",
        "@multitool//tools/helm",
    ],
    env = {
        "ESO_APPLICATION": "$(rootpath //projects/home-cluster/platform/external-secrets:application.yaml)",
        "ESO_ARGOCD_NETWORK_POLICY": "$(rootpath //projects/home-cluster/platform/network-policy:resources/argocd.yaml)",
        "ESO_VALUES": "$(rootpath //projects/home-cluster/platform/external-secrets:values.yaml)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
