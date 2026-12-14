load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "review",
    srcs = [
        "activities.go",
        "basis.go",
        "clients.go",
        "interfaces.go",
        "policy.go",
        "prompt.go",
        "shadow.go",
        "types.go",
        "verify.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/worker/review",
    visibility = ["//projects/factory/v2/worker:__subpackages__"],
    deps = [
        "//projects/factory/v2/worker/activities",
        "//projects/factory/v2/worker/conflict",
        "@in_gopkg_yaml_v3//:yaml_v3",
    ],
)

go_test(
    name = "review_test",
    srcs = [
        "activities_test.go",
        "basis_test.go",
        "policy_test.go",
        "verify_test.go",
    ],
    deps = [
        ":review",
        "//projects/factory/v2/worker/activities",
        "//projects/factory/v2/worker/payloadguard",
    ],
)
