load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "semgreptriage",
    srcs = ["triage.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/semgreptriage",
    visibility = ["//visibility:public"],
)

go_test(
    name = "semgreptriage_test",
    srcs = ["triage_test.go"],
    embed = [":semgreptriage"],
)
