load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "bridge",
    srcs = [
        "auth.go",
        "config.go",
        "discover.go",
        "http.go",
        "service.go",
        "tokenrequest.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/bridge",
    visibility = ["//projects/home-cluster/platform/t3-ate:__subpackages__"],
    deps = [
        "//projects/factory/connector/kagent",
        "//projects/home-cluster/platform/t3-ate/ate",
        "//projects/home-cluster/platform/t3-ate/protocol",
        "@com_github_google_uuid//:uuid",
    ],
)

go_test(
    name = "bridge_test",
    srcs = [
        "discover_test.go",
        "service_test.go",
        "tokenrequest_test.go",
    ],
    embed = [":bridge"],
    deps = [
        "//projects/factory/connector/kagent",
        "//projects/home-cluster/platform/t3-ate/ate",
        "//projects/home-cluster/platform/t3-ate/protocol",
    ],
)

# Anchored package sources for //projects/home-cluster/platform/t3-ate/specs.
filegroup(
    name = "tla_anchored_srcs",
    srcs = glob(
        ["*.go"],
        exclude = ["*_test.go"],
    ),
    visibility = ["//projects/home-cluster/platform/t3-ate/specs:__pkg__"],
)
