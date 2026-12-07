load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "walks",
    srcs = [
        "access.go",
        "hills.go",
        "verdict.go",
        "walks.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/scotland-connector/internal/walks",
    visibility = ["//projects/scotland-connector:__subpackages__"],
    deps = [
        "//projects/scotland-connector/internal/astro",
        "//projects/scotland-connector/internal/camping",
        "//projects/scotland-connector/internal/verdict",
    ],
)

go_test(
    name = "walks_test",
    srcs = [
        "hills_test.go",
        "verdict_test.go",
        "walks_test.go",
    ],
    embed = [":walks"],
    deps = [
        "//projects/scotland-connector/internal/astro",
        "//projects/scotland-connector/internal/verdict",
    ],
)
