load("@rules_go//go:def.bzl", "go_binary", "go_library")

go_library(
    name = "temporal-server_lib",
    srcs = ["main.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/temporal-server",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/v2/temporal-server/auth",
        "//projects/factory/v2/temporal-server/bootstrap",
        "@io_temporal_go_server//common/authorization",
        "@io_temporal_go_server//common/config",
        "@io_temporal_go_server//common/log",
        "@io_temporal_go_server//common/log/tag",
        "@io_temporal_go_server//common/persistence/sql/sqlplugin/postgresql",
        "@io_temporal_go_server//temporal",
    ],
)

go_binary(
    name = "temporal-server",
    embed = [":temporal-server_lib"],
    visibility = ["//projects/factory/v2/temporal-server:__subpackages__"],
)
