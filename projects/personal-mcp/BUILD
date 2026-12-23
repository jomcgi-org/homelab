load("@rules_go//go:def.bzl", "go_library", "go_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

go_library(
    name = "personal-mcp",
    srcs = [
        "campaigns.go",
        "ha.go",
        "mcp.go",
        "policy.go",
        "redact.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/personal-mcp",
    visibility = ["//visibility:public"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "@com_github_lib_pq//:pq",
    ],
)

go_test(
    name = "personal-mcp_test",
    srcs = [
        "campaigns_test.go",
        "limits_test.go",
        "personal_mcp_test.go",
        "policy_test.go",
    ],
    embed = [":personal-mcp"],
    deps = ["//projects/factory/broker/actorjwt"],
)

py_test(
    name = "readme_test",
    srcs = ["readme_test.py"],
    data = ["README.md"],
)
