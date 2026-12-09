load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "syncer",
    srcs = [
        "syncer.go",
        "t3client.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/syncer",
    visibility = ["//projects/home-cluster/platform/t3-ate:__subpackages__"],
    deps = [
        "//projects/home-cluster/platform/t3-ate/acp",
        "//projects/home-cluster/platform/t3-ate/protocol",
        "@io_nhooyr_websocket//:websocket",
    ],
)

go_test(
    name = "syncer_test",
    srcs = ["syncer_test.go"],
    embed = [":syncer"],
    deps = [
        "//projects/home-cluster/platform/t3-ate/acp",
        "//projects/home-cluster/platform/t3-ate/protocol",
        "@io_nhooyr_websocket//:websocket",
    ],
)
