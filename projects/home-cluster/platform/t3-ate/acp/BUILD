load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "acp",
    srcs = [
        "actors.go",
        "client.go",
        "commands.go",
        "git.go",
        "server.go",
        "types.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp",
    visibility = ["//projects/home-cluster/platform/t3-ate:__subpackages__"],
    deps = [
        "//projects/home-cluster/platform/t3-ate/protocol",
        "@com_github_google_uuid//:uuid",
    ],
)

go_test(
    name = "acp_test",
    srcs = ["server_test.go"],
    embed = [":acp"],
    deps = ["//projects/home-cluster/platform/t3-ate/protocol"],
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
