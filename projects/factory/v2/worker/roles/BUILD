load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "roles",
    srcs = ["roles.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/worker/roles",
    visibility = ["//projects/factory/v2/worker:__subpackages__"],
    deps = [
        "@in_gopkg_yaml_v3//:yaml_v3",
    ],
)

go_test(
    name = "roles_test",
    srcs = ["roles_test.go"],
    deps = [":roles"],
)
