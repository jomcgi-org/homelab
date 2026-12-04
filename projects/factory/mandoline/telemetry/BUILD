load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "telemetry",
    srcs = ["telemetry.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/mandoline/telemetry",
    visibility = [
        "//projects/factory/broker:__subpackages__",
        "//projects/factory/lessons:__pkg__",
        "//projects/factory/mandoline:__subpackages__",
    ],
)

go_test(
    name = "telemetry_test",
    srcs = ["telemetry_test.go"],
    embed = [":telemetry"],
)
