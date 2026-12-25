# A minimal subset of the Agent Substrate control API (see ateapi.proto). The
# generated Go files are checked in, like projects/home-cluster/platform/substrate/egress-scan/gate/ateapi,
# so the package builds without a protoc toolchain. Gazelle must not turn
# ateapi.proto into proto rules.
# gazelle:proto disable

load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "ateapi",
    srcs = [
        "ateapi.pb.go",
        "ateapi_grpc.pb.go",
        "fork.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/run/ateapi",
    # keep
    visibility = [
        "//projects/factory:__subpackages__",
        "//projects/session-mesh/homelab/ate-bridge:__pkg__",
    ],
    deps = [
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//reflect/protoreflect",
        "@org_golang_google_protobuf//runtime/protoimpl",
        "@org_golang_google_protobuf//types/known/timestamppb",
    ],
)

go_test(
    name = "ateapi_test",
    srcs = [
        "ateapi_test.go",
        "fork_test.go",
    ],
    embed = [":ateapi"],
    deps = [
        "@org_golang_google_protobuf//encoding/protowire",
        "@org_golang_google_protobuf//proto",
    ],
)

exports_files(["ateapi.proto"])
