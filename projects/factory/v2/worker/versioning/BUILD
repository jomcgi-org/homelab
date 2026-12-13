load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "versioning",
    srcs = ["versioning.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/worker/versioning",
    visibility = ["//projects/factory/v2/worker:__subpackages__"],
    deps = [
        "@io_temporal_go_sdk//worker",
    ],
)

go_test(
    name = "versioning_test",
    srcs = ["versioning_test.go"],
    deps = [
        ":versioning",
        "@io_temporal_go_sdk//worker",
    ],
)
