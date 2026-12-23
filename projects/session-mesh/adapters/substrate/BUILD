# gazelle:ignore

load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "substrate_lib",
    srcs = [
        "http_backend.go",
        "main.go",
        "server.go",
    ],
    importpath = "github.com/jomcgi-org/ate-mesh/adapters/substrate",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/session-mesh/proto/mesh/v1:meshv1",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//proto",
        "@org_golang_google_protobuf//types/known/timestamppb",
        "@org_golang_x_sync//singleflight",
    ],
)

go_binary(
    name = "substrate-adapter",
    embed = [":substrate_lib"],
    visibility = ["//visibility:public"],
)

go_test(
    name = "substrate_test",
    srcs = [
        "http_backend_test.go",
        "server_test.go",
    ],
    embed = [":substrate_lib"],
    deps = [
        "//projects/session-mesh/proto/mesh/v1:meshv1",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
    ],
)
