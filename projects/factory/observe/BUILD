load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "observe",
    srcs = [
        "ci.go",
        "k8s.go",
        "kube.go",
        "mcp.go",
        "prom.go",
        "redact.go",
        "rollout.go",
        "sanitize.go",
        "triage.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/observe",
    visibility = ["//visibility:public"],
    deps = ["//projects/factory/broker/actorjwt"],
)

go_test(
    name = "observe_test",
    srcs = [
        "ci_test.go",
        "observe_test.go",
        "triage_test.go",
    ],
    data = ["@postgres_test//:postgres"],
    embed = [":observe"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/connector/internal/pgtest",
    ],
)
