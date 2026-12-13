load("@rules_go//go:def.bzl", "go_binary", "go_library")

go_library(
    name = "artifacts_lib",
    srcs = ["main.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/artifacts/cmd/artifacts",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/broker/auth",
        "//projects/factory/v2/artifacts/migrations",
        "//projects/factory/v2/artifacts/s3",
        "//projects/factory/v2/artifacts/server",
        "//projects/factory/v2/artifacts/store",
        "@com_github_lib_pq//:pq",
        "@com_github_prometheus_client_golang//prometheus",
        "@com_github_prometheus_client_golang//prometheus/collectors",
        "@com_github_prometheus_client_golang//prometheus/promhttp",
        "@io_k8s_client_go//kubernetes",
        "@io_k8s_client_go//rest",
    ],
)

go_binary(
    name = "artifacts",
    embed = [":artifacts_lib"],
    visibility = ["//projects/factory/v2/artifacts:__subpackages__"],
)
