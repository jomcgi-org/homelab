# gazelle:ignore

load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "broker_meter_lib",
    srcs = [
        "bridge.go",
        "charge_jwt.go",
        "main.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/session-mesh/homelab/broker-meter",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/broker/relay",
        "//projects/factory/broker/v2grants",
        "//projects/session-mesh/proto/mesh/v1:meshv1",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//proto",
        "@org_golang_google_protobuf//types/known/timestamppb",
    ],
)

go_binary(
    name = "broker-meter",
    embed = [":broker_meter_lib"],
    visibility = ["//visibility:public"],
)

go_test(
    name = "broker_meter_test",
    size = "small",
    srcs = ["bridge_test.go"],
    embed = [":broker_meter_lib"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/broker/relay",
        "//projects/session-mesh/proto/mesh/v1:meshv1",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//proto",
    ],
)
