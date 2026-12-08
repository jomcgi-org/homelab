load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "personal-mcp_lib",
    srcs = ["main.go"],
    importpath = "github.com/jomcgi/homelab/projects/personal-mcp/cmd/personal-mcp",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/personal-mcp",
    ],
)

go_binary(
    name = "personal-mcp",
    embed = [":personal-mcp_lib"],
    visibility = ["//projects/personal-mcp/image:__pkg__"],
)

go_test(
    name = "personal-mcp_test",
    srcs = ["main_test.go"],
    embed = [":personal-mcp_lib"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/personal-mcp",
    ],
)
