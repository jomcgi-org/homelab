load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "toolmetrics",
    srcs = ["toolmetrics.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/broker/toolmetrics",
    visibility = ["//projects/factory/broker:__subpackages__"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/broker/auth",
        "//projects/factory/mandoline/telemetry",
        "@com_github_prometheus_client_golang//prometheus",
    ],
)

go_test(
    name = "toolmetrics_test",
    srcs = ["toolmetrics_test.go"],
    embed = [":toolmetrics"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/mandoline/telemetry",
        "@com_github_prometheus_client_golang//prometheus",
        "@com_github_prometheus_client_golang//prometheus/testutil",
    ],
)
