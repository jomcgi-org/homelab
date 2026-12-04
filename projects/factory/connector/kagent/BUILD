load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "kagent",
    srcs = [
        "a2a.go",
        "identity.go",
        "metadata.go",
        "session.go",
        "status.go",
        "stream.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/kagent",
    visibility = ["//visibility:public"],
    deps = [
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_grpc//encoding",
        "@org_golang_google_grpc//mem",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//encoding/protowire",
        "@org_golang_google_protobuf//proto",
        "@org_golang_google_protobuf//types/known/structpb",
    ],
)

go_test(
    name = "kagent_test",
    srcs = [
        "a2a_test.go",
        "identity_test.go",
        "metadata_test.go",
        "status_test.go",
        "stream_test.go",
    ],
    embed = [":kagent"],
    deps = [
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//proto",
        "@org_golang_google_protobuf//types/known/structpb",
    ],
)

# The package sources, for the spec drift check: ../specs/tla-manifest.toml
# anchors symbols here, and //bazel/tla:drift.py reads their callees.
filegroup(
    name = "tla_anchored_srcs",
    srcs = glob(
        ["*.go"],
        exclude = ["*_test.go"],
    ),
    visibility = ["//projects/factory/connector/specs:__pkg__"],
)
