load("@rules_go//go:def.bzl", "go_test")

go_test(
    name = "t3-ate_test",
    srcs = [
        "e2e_test.go",
        "thread_lifecycle_replay_test.go",
    ],
    data = ["//projects/home-cluster/platform/t3-ate/specs:model_inputs"],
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
