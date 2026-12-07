load("@rules_go//go:def.bzl", "go_library")

go_library(
    name = "pgtest",
    testonly = True,
    srcs = ["pgtest.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/pgtest",
    visibility = [
        "//projects/factory/reviewer/cmd/reviewer:__pkg__",
        "//projects/factory/reviewer/review:__pkg__",
    ],
    deps = ["//projects/factory/connector/internal/pgtest"],
)
