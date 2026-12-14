load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "auth",
    srcs = ["auth.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/temporal-server/auth",
    visibility = ["//projects/factory/v2/temporal-server:__subpackages__"],
    deps = [
        "@in_gopkg_yaml_v3//:yaml_v3",
        "@io_temporal_go_server//common/api",
        "@io_temporal_go_server//common/authorization",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//peer",
    ],
)

go_test(
    name = "auth_test",
    srcs = ["auth_test.go"],
    deps = [
        ":auth",
        "@io_temporal_go_api//serviceerror",
        "@io_temporal_go_api//workflowservice/v1:workflowservice",
        "@io_temporal_go_server//common/authorization",
        "@io_temporal_go_server//common/log",
        "@io_temporal_go_server//common/metrics",
        "@io_temporal_go_server//common/namespace",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//health/grpc_health_v1",
        "@org_golang_google_grpc//peer",
        "@org_golang_google_grpc//status",
    ],
)
