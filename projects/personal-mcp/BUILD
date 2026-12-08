load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "personal-mcp",
    srcs = [
        "ha.go",
        "mcp.go",
        "redact.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/personal-mcp",
    visibility = ["//visibility:public"],
    deps = ["//projects/factory/broker/actorjwt"],
)

go_test(
    name = "personal-mcp_test",
    srcs = ["personal_mcp_test.go"],
    embed = [":personal-mcp"],
    deps = ["//projects/factory/broker/actorjwt"],
)
