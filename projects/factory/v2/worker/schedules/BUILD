load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "schedules",
    srcs = [
        "catalog.go",
        "escaped_defects.go",
        "fix_verdicts.go",
        "orphan_sweep.go",
        "reconcile.go",
        "session_merge.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/worker/schedules",
    visibility = ["//projects/factory/v2/worker:__subpackages__"],
    deps = [
        "//projects/factory/run/ateapi",
        "//projects/factory/v2/worker/activities",
        "//projects/factory/v2/worker/roles",
        "@io_temporal_go_api//enums/v1:enums",
        "@io_temporal_go_api//serviceerror",
        "@io_temporal_go_sdk//client",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
    ],
)

go_test(
    name = "schedules_test",
    srcs = [
        "catalog_test.go",
        "escaped_defects_test.go",
        "fix_verdicts_test.go",
        "orphan_sweep_test.go",
        "reconcile_test.go",
        "session_merge_test.go",
    ],
    deps = [
        ":schedules",
        "//projects/factory/run/ateapi",
        "//projects/factory/v2/worker/activities",
        "//projects/factory/v2/worker/payloadguard",
        "//projects/factory/v2/worker/roles",
        "@io_temporal_go_api//serviceerror",
        "@io_temporal_go_sdk//client",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//types/known/timestamppb",
    ],
)
