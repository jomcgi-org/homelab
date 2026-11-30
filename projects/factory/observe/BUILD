load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "observe",
    srcs = [
        "k8s.go",
        "kube.go",
        "mcp.go",
        "prom.go",
        "redact.go",
        "rollout.go",
        "sanitize.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/observe",
    visibility = ["//visibility:public"],
    deps = ["//projects/factory/broker/actorjwt"],
)

go_test(
    name = "observe_test",
    srcs = ["observe_test.go"],
    embed = [":observe"],
    deps = ["//projects/factory/broker/actorjwt"],
)
