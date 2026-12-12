load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "reviewer_lib",
    srcs = [
        "main.go",
        "wake.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/reviewer/cmd/reviewer",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/connector/github",
        "//projects/factory/connector/itsaplan",
        "//projects/factory/connector/kagent",
        "//projects/factory/reviewer/config",
        "//projects/factory/reviewer/metrics",
        "//projects/factory/reviewer/review",
        "//projects/factory/taskpin",
        "@com_github_lib_pq//:pq",
        "@com_github_prometheus_client_golang//prometheus",
        "@com_github_prometheus_client_golang//prometheus/collectors",
        "@com_github_prometheus_client_golang//prometheus/promhttp",
        "@io_opentelemetry_go_otel//:otel",
        "@io_opentelemetry_go_otel//attribute",
        "@io_opentelemetry_go_otel_exporters_otlp_otlptrace_otlptracegrpc//:otlptracegrpc",
        "@io_opentelemetry_go_otel_sdk//resource",
        "@io_opentelemetry_go_otel_sdk//trace",
    ],
)

go_binary(
    name = "reviewer",
    embed = [":reviewer_lib"],
    visibility = ["//projects/factory/reviewer:__subpackages__"],
)

go_test(
    name = "reviewer_test",
    srcs = [
        "main_test.go",
        "wake_test.go",
    ],
    embed = [":reviewer_lib"],
    visibility = ["//projects/factory/connector/dispatch:__pkg__"],
    deps = [
        "//projects/factory/connector/github",
        "//projects/factory/reviewer/review",
        "@com_github_lib_pq//:pq",
        "@com_github_prometheus_client_golang//prometheus",
    ],
)
