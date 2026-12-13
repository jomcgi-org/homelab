load("@rules_go//go:def.bzl", "go_library")

go_library(
    name = "pgtest",
    testonly = True,
    srcs = ["pgtest.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest",
    visibility = [
        "//projects/factory/broker:__subpackages__",
        "//projects/factory/v2:__subpackages__",
    ],
    deps = [
        "//projects/factory/v2/artifacts/migrations",
        "@com_github_lib_pq//:pq",
    ],
)
