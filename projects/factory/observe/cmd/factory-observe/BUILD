load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "factory-observe_lib",
    srcs = ["main.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/observe/cmd/factory-observe",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/observe",
        "@com_github_lib_pq//:pq",
        "@io_k8s_client_go//rest",
    ],
)

go_binary(
    name = "factory-observe",
    embed = [":factory-observe_lib"],
    visibility = ["//projects/factory/connector/image:__pkg__"],
)

go_test(
    name = "factory-observe_test",
    srcs = ["main_test.go"],
    embed = [":factory-observe_lib"],
    deps = ["//projects/factory/observe"],
)
