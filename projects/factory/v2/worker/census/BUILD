load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "census",
    srcs = ["census.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/worker/census",
    visibility = ["//projects/factory/v2/worker:__subpackages__"],
    deps = [
        "//projects/factory/run/ateapi",
        "@com_github_prometheus_client_golang//prometheus",
        "@org_golang_google_grpc//metadata",
    ],
)

go_test(
    name = "census_test",
    srcs = ["census_test.go"],
    deps = [
        ":census",
        "//projects/factory/run/ateapi",
        "@com_github_prometheus_client_golang//prometheus",
        "@com_github_prometheus_client_model//go",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
    ],
)
