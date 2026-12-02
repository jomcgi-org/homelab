load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "alerts",
    srcs = [
        "alerts.go",
        "prometheus.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/alerts",
    visibility = ["//projects/factory/connector:__subpackages__"],
    deps = [
        "//projects/factory/connector/internal/tracing",
        "//projects/factory/connector/itsaplan",
        "@io_opentelemetry_go_otel//attribute",
    ],
)

go_test(
    name = "alerts_test",
    srcs = ["alerts_test.go"],
    data = ["@postgres_test//:postgres"],
    embed = [":alerts"],
    deps = [
        "//projects/factory/connector/internal/pgtest",
        "//projects/factory/connector/itsaplan",
    ],
)
