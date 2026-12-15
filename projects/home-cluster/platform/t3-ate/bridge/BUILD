load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "bridge",
    srcs = [
        "artifacts.go",
        "auth.go",
        "config.go",
        "http.go",
        "service.go",
        "temporal.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/bridge",
    visibility = ["//projects/home-cluster/platform/t3-ate:__subpackages__"],
    deps = [
        "//projects/home-cluster/platform/t3-ate/ate",
        "//projects/home-cluster/platform/t3-ate/protocol",
        "@com_github_google_uuid//:uuid",
        "@io_temporal_go_sdk//client",
    ],
)

go_test(
    name = "bridge_test",
    srcs = [
        "artifacts_test.go",
        "service_test.go",
        "temporal_test.go",
    ],
    embed = [":bridge"],
    deps = [
        "//projects/home-cluster/platform/t3-ate/ate",
        "//projects/home-cluster/platform/t3-ate/protocol",
    ],
)

exports_files(
    [
        "service.go",
    ],
    visibility = ["//projects/home-cluster/platform/t3-ate/specs:__pkg__"],
)
