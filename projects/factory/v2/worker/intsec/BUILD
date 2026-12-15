load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "intsec",
    srcs = [
        "apply.go",
        "clients.go",
        "embargo.go",
        "guard.go",
        "runner.go",
        "verify.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/worker/intsec",
    visibility = ["//projects/factory/v2/worker:__subpackages__"],
    deps = [
        "//projects/factory/v2/worker/activities",
        "//projects/factory/v2/worker/review",
        "//projects/factory/v2/worker/schedules",
        "@io_temporal_go_sdk//temporal",
    ],
)

go_test(
    name = "intsec_test",
    srcs = [
        "activities_test.go",
        "clients_test.go",
        "embargo_test.go",
        "guard_test.go",
        "verify_test.go",
    ],
    deps = [
        ":intsec",
        "//projects/factory/v2/worker/activities",
        "//projects/factory/v2/worker/payloadguard",
        "//projects/factory/v2/worker/schedules",
        "@io_temporal_go_sdk//temporal",
    ],
)
