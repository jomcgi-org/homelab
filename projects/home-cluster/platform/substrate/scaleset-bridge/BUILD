load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")
load("//bazel/tools/oci:go_image.bzl", "go_image")

go_library(
    name = "scaleset-bridge_lib",
    srcs = [
        "config.go",
        "main.go",
        "metrics.go",
        "scaler.go",
        "substrate.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/scaleset-bridge",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/run",
        "//projects/factory/run/ateapi",
        "@com_github_actions_scaleset//:scaleset",
        "@com_github_actions_scaleset//listener",
        "@com_github_google_uuid//:uuid",
        "@com_github_prometheus_client_golang//prometheus",
        "@com_github_prometheus_client_golang//prometheus/promhttp",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//status",
    ],
)

go_binary(
    name = "scaleset-bridge",
    embed = [":scaleset-bridge_lib"],
    pure = "on",
    static = "on",
    visibility = ["//visibility:public"],
)

go_test(
    name = "scaleset-bridge_test",
    srcs = [
        "config_test.go",
        "scaler_test.go",
        "substrate_test.go",
    ],
    embed = [":scaleset-bridge_lib"],
    deps = [
        "//projects/factory/run/ateapi",
        "@com_github_actions_scaleset//:scaleset",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_grpc//status",
        "@org_golang_google_grpc//test/bufconn",
        "@org_golang_google_protobuf//types/known/timestamppb",
    ],
)

go_image(
    name = "image",
    binary = ":scaleset-bridge",
    repository = "ghcr.io/jomcgi/homelab/projects/home-cluster/platform/substrate/scaleset-bridge",
)
