load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "activities",
    srcs = [
        "activities.go",
        "review_admission.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/worker/activities",
    visibility = ["//projects/factory/v2:__subpackages__"],
    deps = [
        "//projects/factory/run/ateapi",
        "//projects/factory/v2/worker/conflict",
        "@io_temporal_go_sdk//activity",
        "@io_temporal_go_sdk//temporal",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
    ],
)

go_test(
    name = "activities_test",
    srcs = [
        "activities_test.go",
        "review_admission_test.go",
    ],
    deps = [
        ":activities",
        "//projects/factory/run/ateapi",
        "//projects/factory/v2/worker/conflict",
        "//projects/factory/v2/worker/payloadguard",
        "@io_temporal_go_sdk//temporal",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//types/known/timestamppb",
    ],
)
