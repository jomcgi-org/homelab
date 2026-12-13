load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "otlp",
    srcs = ["relay.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/artifacts/otlp",
    visibility = ["//projects/factory/v2/artifacts:__subpackages__"],
)

go_test(
    name = "otlp_test",
    srcs = ["relay_test.go"],
    embed = [":otlp"],
)
