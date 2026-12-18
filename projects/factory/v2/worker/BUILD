load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "worker_lib",
    srcs = [
        "live_wiring.go",
        "main.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/worker",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/run/ateapi",
        "//projects/factory/v2/worker/activities",
        "//projects/factory/v2/worker/author",
        "//projects/factory/v2/worker/census",
        "//projects/factory/v2/worker/intsec",
        "//projects/factory/v2/worker/payloadguard",
        "//projects/factory/v2/worker/review",
        "//projects/factory/v2/worker/roles",
        "//projects/factory/v2/worker/schedules",
        "//projects/factory/v2/worker/versioning",
        "//projects/factory/v2/worker/workflows",
        "@com_github_prometheus_client_golang//prometheus",
        "@com_github_prometheus_client_golang//prometheus/promhttp",
        "@io_temporal_go_api//enums/v1:enums",
        "@io_temporal_go_api//serviceerror",
        "@io_temporal_go_api//workflowservice/v1:workflowservice",
        "@io_temporal_go_sdk//client",
        "@io_temporal_go_sdk//interceptor",
        "@io_temporal_go_sdk//worker",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//credentials",
    ],
)

go_binary(
    name = "worker",
    embed = [":worker_lib"],
    visibility = ["//projects/factory/v2/worker:__subpackages__"],
)

go_test(
    name = "worker_test",
    srcs = [
        "live_wiring_test.go",
        "main_test.go",
    ],
    embed = [":worker_lib"],
    deps = [
        "//projects/factory/v2/worker/author",
        "//projects/factory/v2/worker/intsec",
        "//projects/factory/v2/worker/review",
        "//projects/factory/v2/worker/roles",
        "//projects/factory/v2/worker/schedules",
        "//projects/factory/v2/worker/workflows",
        "@io_temporal_go_api//serviceerror",
        "@io_temporal_go_api//workflowservice/v1:workflowservice",
        "@io_temporal_go_sdk//activity",
        "@io_temporal_go_sdk//client",
        "@io_temporal_go_sdk//worker",
        "@io_temporal_go_sdk//workflow",
    ],
)
