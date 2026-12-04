load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "lessons",
    srcs = ["lessons.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/lessons",
    visibility = ["//projects/factory:__subpackages__"],
    deps = ["//projects/factory/mandoline/telemetry"],
)

go_test(
    name = "lessons_test",
    srcs = ["lessons_test.go"],
    embed = [":lessons"],
)
