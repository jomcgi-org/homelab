load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "acp",
    srcs = [
        "client.go",
        "commands.go",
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
