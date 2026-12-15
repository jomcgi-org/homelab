load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "notify",
    srcs = ["notify.go"],
    importpath = "github.com/jomcgi/homelab/projects/bosun/notify",
    visibility = ["//projects/bosun:__subpackages__"],
)

go_test(
    name = "notify_test",
    srcs = ["notify_test.go"],
    embed = [":notify"],
)
