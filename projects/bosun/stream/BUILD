load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "stream",
    srcs = ["stream.go"],
    importpath = "github.com/jomcgi/homelab/projects/bosun/stream",
    visibility = [
        "//projects/bosun:__subpackages__",
        "//projects/factory/discord:__subpackages__",
    ],
)

go_test(
    name = "stream_test",
    srcs = ["stream_test.go"],
    embed = [":stream"],
)
