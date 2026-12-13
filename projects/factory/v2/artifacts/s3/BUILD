load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "s3",
    srcs = ["s3.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/artifacts/s3",
    visibility = ["//projects/factory/v2/artifacts:__subpackages__"],
)

go_test(
    name = "s3_test",
    srcs = ["s3_test.go"],
    embed = [":s3"],
)
