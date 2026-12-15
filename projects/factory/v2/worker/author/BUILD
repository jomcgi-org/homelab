load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "author",
    srcs = [
        "activities.go",
        "bundle.go",
        "clients.go",
        "compensation.go",
        "itsaplan.go",
        "policy.go",
        "pushguard.go",
        "types.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/worker/author",
    visibility = ["//projects/factory/v2/worker:__subpackages__"],
    deps = [
        "//projects/factory/v2/worker/activities",
        "//projects/factory/v2/worker/conflict",
        "//projects/factory/v2/worker/review",
        "@io_temporal_go_sdk//temporal",
    ],
)

go_test(
    name = "author_test",
    srcs = [
        "activities_test.go",
        "bundle_test.go",
        "clients_test.go",
        "compensation_test.go",
        "itsaplan_test.go",
        "policy_test.go",
        "pushguard_test.go",
    ],
    embed = [":author"],
    deps = [
        "//projects/factory/v2/worker/activities",
        "//projects/factory/v2/worker/conflict",
        "//projects/factory/v2/worker/review",
    ],
)
