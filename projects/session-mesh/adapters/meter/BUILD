# gazelle:ignore

load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "meter_lib",
    srcs = [
        "ledger.go",
        "main.go",
        "server.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/session-mesh/adapters/meter",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/session-mesh/proto/mesh/v1:meshv1",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//proto",
        "@org_golang_google_protobuf//types/known/timestamppb",
    ],
)

go_binary(
    name = "meter-adapter",
    embed = [":meter_lib"],
    visibility = ["//visibility:public"],
)

go_test(
    name = "meter_test",
    srcs = ["server_test.go"],
    embed = [":meter_lib"],
    deps = [
        "//projects/session-mesh/proto/mesh/v1:meshv1",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//proto",
    ],
)
