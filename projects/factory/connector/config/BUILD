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

# The package sources, for the spec drift check: ../specs/tla-manifest.toml
# anchors symbols here, and //bazel/tla:drift.py reads their callees.
filegroup(
    name = "tla_anchored_srcs",
    srcs = glob(
        ["*.go"],
        exclude = ["*_test.go"],
    ),
    visibility = ["//projects/factory/connector/specs:__pkg__"],
)
