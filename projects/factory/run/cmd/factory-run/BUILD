load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "factory-run_lib",
    srcs = ["main.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/run/cmd/factory-run",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/run",
        "@com_github_prometheus_client_golang//prometheus/promhttp",
        "@io_opentelemetry_go_otel//:otel",
        "@io_opentelemetry_go_otel//attribute",
        "@io_opentelemetry_go_otel_exporters_otlp_otlptrace_otlptracegrpc//:otlptracegrpc",
        "@io_opentelemetry_go_otel_sdk//resource",
        "@io_opentelemetry_go_otel_sdk//trace",
    ],
)

go_binary(
    name = "factory-run",
    embed = [":factory-run_lib"],
    visibility = ["//projects/factory/run/image:__pkg__"],
)

go_test(
    name = "factory-run_test",
    srcs = ["main_test.go"],
    embed = [":factory-run_lib"],
)
