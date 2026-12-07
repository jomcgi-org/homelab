load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "holdruling",
    srcs = ["holdruling.go"],
    embedsrcs = ["contract.md"],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/holdruling",
    visibility = ["//visibility:public"],
)

go_test(
    name = "holdruling_test",
    srcs = ["holdruling_test.go"],
    embed = [":holdruling"],
)
