load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "run",
    srcs = [
        "ateclient.go",
        "catalog.go",
        "discover.go",
        "mcp.go",
        "metrics.go",
        "router.go",
        "search.go",
        "tls.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/run",
    visibility = ["//visibility:public"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/run/ateapi",
        "@com_github_google_uuid//:uuid",
        "@com_github_prometheus_client_golang//prometheus",
        "@com_github_prometheus_client_golang//prometheus/collectors",
        "@in_gopkg_yaml_v3//:yaml_v3",
        "@io_opentelemetry_go_otel//:otel",
        "@io_opentelemetry_go_otel//attribute",
        "@io_opentelemetry_go_otel//codes",
        "@io_opentelemetry_go_otel_trace//:trace",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
    ],
)

go_test(
    name = "run_test",
    srcs = ["run_test.go"],
    data = ["//projects/home-cluster/platform/substrate/gvisor-fork/code-runner:test_run"],
    embed = [":run"],
    env = {"RUNNER_BIN": "$(rootpath //projects/home-cluster/platform/substrate/gvisor-fork/code-runner:test_run)"},
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/run/ateapi",
        "@io_opentelemetry_go_otel//:otel",
        "@io_opentelemetry_go_otel_sdk//trace",
        "@io_opentelemetry_go_otel_sdk//trace/tracetest",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
    ],
)
