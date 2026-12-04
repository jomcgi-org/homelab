load("@rules_go//go:def.bzl", "go_library", "go_test")

exports_files(
    [
        "cases.json",
        "rule.json",
    ],
    visibility = ["//projects/factory-storyboard:__pkg__"],
)

go_library(
    name = "publishrule",
    srcs = ["rule.go"],
    embedsrcs = ["rule.json"],
    importpath = "github.com/jomcgi/homelab/projects/factory-storyboard/publishrule",
    visibility = ["//visibility:public"],
)

go_test(
    name = "publishrule_test",
    srcs = ["rule_test.go"],
    embed = [":publishrule"],
    embedsrcs = ["cases.json"],
)
