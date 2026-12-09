load("@rules_go//go:def.bzl", "go_test")

go_test(
    name = "t3_ate_e2e_test",
    srcs = ["e2e_test.go"],
    deps = [
        "//projects/factory/connector/kagent",
        "//projects/home-cluster/platform/t3-ate/acp",
        "//projects/home-cluster/platform/t3-ate/ate",
        "//projects/home-cluster/platform/t3-ate/bridge",
        "//projects/home-cluster/platform/t3-ate/protocol",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_protobuf//encoding/protowire",
    ],
)

go_test(
    name = "t3-ate_test",
    srcs = ["e2e_test.go"],
    deps = [
        "//projects/factory/connector/kagent",
        "//projects/home-cluster/platform/t3-ate/acp",
        "//projects/home-cluster/platform/t3-ate/ate",
        "//projects/home-cluster/platform/t3-ate/bridge",
        "//projects/home-cluster/platform/t3-ate/protocol",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_protobuf//encoding/protowire",
    ],
)
