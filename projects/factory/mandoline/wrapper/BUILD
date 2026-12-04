load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "wrapper",
    srcs = [
        "args.go",
        "telemetry.go",
        "wrapper.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/mandoline/wrapper",
    visibility = ["//projects/factory/mandoline:__subpackages__"],
    deps = [
        "//projects/factory/mandoline",
        "//projects/factory/mandoline/telemetry",
    ],
)

go_test(
    name = "wrapper_test",
    srcs = ["wrapper_test.go"],
    embed = [":wrapper"],
    deps = ["//projects/factory/mandoline/telemetry"],
)
