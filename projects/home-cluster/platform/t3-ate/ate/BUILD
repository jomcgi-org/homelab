load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "ate",
    srcs = [
        "client.go",
        "tls.go",
        "wire.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/ate",
    visibility = ["//projects/home-cluster/platform/t3-ate:__subpackages__"],
    deps = [
        "//projects/home-cluster/platform/t3-ate/protocol",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//encoding",
        "@org_golang_google_grpc//mem",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//encoding/protowire",
    ],
)

go_test(
    name = "ate_test",
    srcs = ["client_test.go"],
    embed = [":ate"],
    deps = [
        "//projects/home-cluster/platform/t3-ate/protocol",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//encoding/protowire",
    ],
)
