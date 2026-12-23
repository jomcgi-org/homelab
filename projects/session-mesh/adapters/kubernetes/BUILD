# gazelle:ignore

load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "kubernetes_lib",
    srcs = [
        "kube_backend.go",
        "main.go",
        "server.go",
    ],
    importpath = "github.com/jomcgi-org/ate-mesh/adapters/kubernetes",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/session-mesh/proto/mesh/v1:meshv1",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//types/known/timestamppb",
        "@org_golang_x_sync//singleflight",
    ],
)

go_binary(
    name = "kubernetes-adapter",
    embed = [":kubernetes_lib"],
    visibility = ["//visibility:public"],
)

go_test(
    name = "kubernetes_test",
    srcs = [
        "kube_backend_test.go",
        "server_test.go",
    ],
    embed = [":kubernetes_lib"],
    deps = [
        "//projects/session-mesh/proto/mesh/v1:meshv1",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
    ],
)
