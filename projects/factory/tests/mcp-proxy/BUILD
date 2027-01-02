load("@bazel_skylib//:bzl_library.bzl", "bzl_library")
load("@rules_go//go:def.bzl", "go_test")

exports_files(["agentgateway.bzl"])

bzl_library(
    name = "agentgateway",
    srcs = ["agentgateway.bzl"],
    visibility = ["//visibility:public"],
)

go_test(
    name = "mcp-proxy_test",
    size = "large",
    srcs = ["proxy_test.go"],
    data = [
        "//projects/factory/chart:mcp_proxy_manifest",
        "//projects/home-cluster/platform/substrate/gvisor-fork/code-runner:test_run",
        "@factory_agentgateway_binary//:agentgateway",
        "@factory_agentgateway_binary//:digest",
    ],
    env = {
        "AGENTGATEWAY": "$(rootpath @factory_agentgateway_binary//:agentgateway)",
        "AGENTGATEWAY_DIGEST": "$(rootpath @factory_agentgateway_binary//:digest)",
        "PROXY_MANIFEST": "$(rootpath //projects/factory/chart:mcp_proxy_manifest)",
        "RUNNER_BIN": "$(rootpath //projects/home-cluster/platform/substrate/gvisor-fork/code-runner:test_run)",
    },
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = [
        "//projects/factory/run",
        "@in_gopkg_yaml_v3//:yaml_v3",
        "@io_k8s_client_go//util/cert",
    ],
)
