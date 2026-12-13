load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "config",
    srcs = ["config.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/config",
    visibility = ["//visibility:public"],
    deps = [
        "//projects/factory/connector/kagent",
        "//projects/factory/connector/planner",
        "//projects/factory/connector/provenance",
        "@in_gopkg_yaml_v3//:yaml_v3",
    ],
)

go_test(
    name = "config_test",
    srcs = ["config_test.go"],
    data = ["testdata/deploy.yaml"],
    embed = [":config"],
    deps = ["@in_gopkg_yaml_v3//:yaml_v3"],
)

exports_files(
    [
        "config.go",
    ],
    visibility = ["//projects/factory/connector/specs:__pkg__"],
)
