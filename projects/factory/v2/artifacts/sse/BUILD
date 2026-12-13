load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "sse",
    srcs = ["hub.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/artifacts/sse",
    visibility = ["//projects/factory/v2/artifacts:__subpackages__"],
)

go_test(
    name = "sse_test",
    srcs = ["hub_test.go"],
    embed = [":sse"],
)
