load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "conflict",
    srcs = ["conflict.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/worker/conflict",
    visibility = ["//projects/factory/v2/worker:__subpackages__"],
    deps = [
        "@io_temporal_go_sdk//temporal",
    ],
)

go_test(
    name = "conflict_test",
    srcs = ["conflict_test.go"],
    deps = [
        ":conflict",
        "@io_temporal_go_sdk//temporal",
        "@io_temporal_go_sdk//testsuite",
        "@io_temporal_go_sdk//workflow",
    ],
)
