load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "criteria",
    srcs = ["criteria.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/itsaplan/criteria",
    visibility = ["//visibility:public"],
)

go_test(
    name = "criteria_test",
    srcs = ["criteria_test.go"],
    embed = [":criteria"],
)
