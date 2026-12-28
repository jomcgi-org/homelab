# gazelle:ignore

load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "meter_lib",
    srcs = [
        "ledger.go",
        "main.go",
        "postgres.go",
        "server.go",
    ],
    embedsrcs = ["schema.sql"],
    importpath = "github.com/jomcgi-org/ate-mesh/adapters/meter",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/session-mesh/proto/mesh/v1:meshv1",
        "@com_github_lib_pq//:pq",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//metadata",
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
    size = "medium",
    srcs = [
        "ledger_stateful_test.go",
        "postgres_test.go",
        "server_test.go",
    ],
    data = ["@postgres_test//:postgres"],
    embed = [":meter_lib"],
    deps = [
        "//projects/session-mesh/proto/mesh/v1:meshv1",
        "@com_github_lib_pq//:pq",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//proto",
    ],
)
