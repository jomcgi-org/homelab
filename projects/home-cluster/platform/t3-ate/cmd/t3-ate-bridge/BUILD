load("@rules_go//go:def.bzl", "go_binary", "go_library")

go_library(
    name = "t3-ate-bridge_lib",
    srcs = ["main.go"],
    importpath = "github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/cmd/t3-ate-bridge",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/connector/kagent",
        "//projects/home-cluster/platform/t3-ate/ate",
        "//projects/home-cluster/platform/t3-ate/bridge",
    ],
)

go_binary(
    name = "t3-ate-bridge",
    embed = [":t3-ate-bridge_lib"],
    visibility = ["//projects/home-cluster/platform/t3-ate:__subpackages__"],
)
