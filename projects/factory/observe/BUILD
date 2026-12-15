load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "observe",
    srcs = [
        "ci.go",
        "honeycomb.go",
        "k8s.go",
        "kube.go",
        "mcp.go",
        "prom.go",
        "redact.go",
        "rollout.go",
        "sanitize.go",
        "sql.go",
        "triage.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/observe",
    visibility = ["//visibility:public"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "@com_github_lib_pq//:pq",
    ],
)

go_test(
    name = "observe_test",
    srcs = [
        "ci_test.go",
        "factory_agents_test.go",
        "honeycomb_test.go",
        "observe_test.go",
        "sql_test.go",
        "triage_test.go",
        "v2_observe_test.go",
    ],
    # Below Bazel's 300 s, so a hang prints every goroutine.
    args = ["-test.timeout=240s"],
    data = ["@postgres_test//:postgres"],
    embed = [":observe"],
    deps = [
        "//projects/factory-storyboard/publishrule",
        "//projects/factory/broker/actorjwt",
        "//projects/factory/connector/internal/pgtest",
        "//projects/factory/connector/migrations",
        "//projects/factory/v2/artifacts/migrations",
    ],
)
