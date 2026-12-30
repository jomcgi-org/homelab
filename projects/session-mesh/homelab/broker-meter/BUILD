# gazelle:ignore

load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "broker_meter_lib",
    srcs = [
        "auth.go",
        "bridge.go",
        "budget.go",
        "charge_jwt.go",
        "ledger.go",
        "main.go",
        "metrics.go",
        "refusal.go",
    ],
    embedsrcs = ["schema.sql"],
    importpath = "github.com/jomcgi/homelab/projects/session-mesh/homelab/broker-meter",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/broker/v2grants",
        "@com_github_jomcgi_org_ate_mesh//proto/mesh/v1:mesh",
        "@com_github_lib_pq//:pq",
        "@com_github_prometheus_client_golang//prometheus",
        "@com_github_prometheus_client_golang//prometheus/promhttp",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//proto",
        "@org_golang_google_protobuf//types/known/timestamppb",
    ],
)

go_binary(
    name = "broker-meter",
    embed = [":broker_meter_lib"],
    visibility = ["//visibility:public"],
)

go_test(
    name = "broker_meter_test",
    size = "medium",
    srcs = [
        "account_only_test.go",
        "bridge_stateful_test.go",
        "bridge_test.go",
        "budget_test.go",
        "memory_test.go",
        "metrics_test.go",
        "postgres_test.go",
    ],
    data = ["@postgres_test//:postgres"],
    embed = [":broker_meter_lib"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/v2/artifacts/pgtest",
        "@com_github_jomcgi_org_ate_mesh//proto/mesh/v1:mesh",
        "@com_github_lib_pq//:pq",
        "@com_github_prometheus_client_golang//prometheus/testutil",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//proto",
    ],
)
