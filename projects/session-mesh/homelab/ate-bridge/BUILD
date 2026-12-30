# gazelle:ignore

load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "ate_bridge_lib",
    srcs = [
        "bridge.go",
        "main.go",
        "metrics.go",
        "service_auth.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/session-mesh/homelab/ate-bridge",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/run/ateapi",
        "@com_github_jomcgi_org_ate_mesh//proto/mesh/v1:mesh",
        "@com_github_prometheus_client_golang//prometheus",
        "@com_github_prometheus_client_golang//prometheus/promhttp",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//encoding/protojson",
        "@org_golang_google_protobuf//proto",
        "@org_golang_google_protobuf//types/known/timestamppb",
        "@org_golang_x_sync//singleflight",
    ],
)

go_binary(
    name = "ate-bridge",
    embed = [":ate_bridge_lib"],
    visibility = ["//visibility:public"],
)

go_test(
    name = "ate_bridge_test",
    srcs = [
        "bridge_test.go",
        "metrics_test.go",
        "service_auth_test.go",
    ],
    embed = [":ate_bridge_lib"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/run/ateapi",
        "@com_github_jomcgi_org_ate_mesh//proto/mesh/v1:mesh",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//proto",
    ],
)
