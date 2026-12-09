load("@rules_go//go:def.bzl", "go_binary", "go_library")

go_library(
    name = "t3-ate-sync_lib",
    srcs = ["main.go"],
    importpath = "github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/cmd/t3-ate-sync",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/home-cluster/platform/t3-ate/acp",
        "//projects/home-cluster/platform/t3-ate/syncer",
    ],
)

go_binary(
    name = "t3-ate-sync",
    embed = [":t3-ate-sync_lib"],
    visibility = ["//visibility:public"],
)
