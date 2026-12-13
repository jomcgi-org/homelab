load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "payloadguard",
    srcs = ["payloadguard.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard",
    visibility = ["//projects/factory/v2/worker:__subpackages__"],
    deps = [
        "@io_temporal_go_api//common/v1:common",
        "@io_temporal_go_sdk//client",
        "@io_temporal_go_sdk//converter",
        "@io_temporal_go_sdk//interceptor",
        "@io_temporal_go_sdk//temporal",
        "@io_temporal_go_sdk//workflow",
    ],
)

go_test(
    name = "payloadguard_test",
    srcs = ["payloadguard_test.go"],
    deps = [
        ":payloadguard",
        "@io_temporal_go_api//common/v1:common",
        "@io_temporal_go_sdk//client",
        "@io_temporal_go_sdk//converter",
        "@io_temporal_go_sdk//interceptor",
        "@io_temporal_go_sdk//testsuite",
        "@io_temporal_go_sdk//worker",
        "@io_temporal_go_sdk//workflow",
    ],
)
