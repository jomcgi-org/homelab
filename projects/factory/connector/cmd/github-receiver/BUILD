load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "github-receiver_lib",
    srcs = ["main.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/cmd/github-receiver",
    visibility = ["//visibility:private"],
    deps = [
        "@com_github_lib_pq//:pq",
        "@org_golang_x_sync//semaphore",
    ],
)

go_binary(
    name = "github-receiver",
    embed = [":github-receiver_lib"],
    visibility = ["//visibility:public"],
)

go_test(
    name = "github-receiver_test",
    srcs = [
        "main_test.go",
        "server_test.go",
    ],
    data = ["@postgres_test//:postgres"],
    embed = [":github-receiver_lib"],
    deps = [
        "//projects/factory/connector/internal/pgtest",
        "@com_github_lib_pq//:pq",
    ],
)
