load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "bootstrap",
    srcs = ["bootstrap.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/temporal-server/bootstrap",
    visibility = ["//projects/factory/v2/temporal-server:__subpackages__"],
    deps = [
        "@com_github_google_uuid//:uuid",
        "@io_temporal_go_api//enums/v1:enums",
        "@io_temporal_go_api//serviceerror",
        "@io_temporal_go_server//api/persistence/v1:persistence",
        "@io_temporal_go_server//common",
        "@io_temporal_go_server//common/config",
        "@io_temporal_go_server//common/headers",
        "@io_temporal_go_server//common/log",
        "@io_temporal_go_server//common/log/tag",
        "@io_temporal_go_server//common/metrics",
        "@io_temporal_go_server//common/persistence",
        "@io_temporal_go_server//common/persistence/client",
        "@io_temporal_go_server//common/persistence/serialization",
        "@io_temporal_go_server//common/resolver",
        "@io_temporal_go_server//common/telemetry",
        "@io_temporal_go_server//temporal",
        "@io_temporal_go_server//tools/common/schema",
        "@io_temporal_go_server//tools/sql",
        "@org_golang_google_protobuf//types/known/durationpb",
    ],
)

go_test(
    name = "bootstrap_test",
    srcs = ["bootstrap_test.go"],
    deps = [
        ":bootstrap",
        "@io_temporal_go_api//serviceerror",
        "@io_temporal_go_server//common/config",
        "@io_temporal_go_server//common/log",
        "@io_temporal_go_server//common/persistence",
        "@io_temporal_go_server//schema",
    ],
)
