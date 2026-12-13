load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "server",
    srcs = [
        "auth.go",
        "metrics.go",
        "server.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/artifacts/server",
    visibility = ["//projects/factory/v2/artifacts:__subpackages__"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/broker/auth",
        "//projects/factory/v2/artifacts/otlp",
        "//projects/factory/v2/artifacts/s3",
        "//projects/factory/v2/artifacts/sse",
        "//projects/factory/v2/artifacts/store",
        "@com_github_prometheus_client_golang//prometheus",
    ],
)

go_test(
    name = "server_test",
    srcs = ["server_test.go"],
    data = ["@postgres_test//:postgres"],
    embed = [":server"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/broker/auth",
        "//projects/factory/v2/artifacts/pgtest",
        "//projects/factory/v2/artifacts/s3",
        "//projects/factory/v2/artifacts/store",
        "@com_github_prometheus_client_golang//prometheus",
        "@io_k8s_api//authentication/v1:authentication",
        "@io_k8s_apimachinery//pkg/runtime",
        "@io_k8s_client_go//kubernetes/fake",
        "@io_k8s_client_go//testing",
    ],
)
