load("@rules_go//go:def.bzl", "go_binary", "go_library")

go_binary(
    name = "migrationlist",
    testonly = True,
    embed = [":migrationlist_lib"],
    visibility = ["//projects/factory/tests/itsaplan:__pkg__"],
)

go_library(
    name = "migrationlist_lib",
    srcs = ["main.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/tests/itsaplan/migrationlist",
    visibility = ["//visibility:private"],
    deps = ["//projects/factory/connector/migrations"],
)
