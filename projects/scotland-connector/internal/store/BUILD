load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "store",
    srcs = [
        "access.go",
        "aurora.go",
        "hills.go",
        "roadworks.go",
        "store.go",
        "summits.go",
        "walks.go",
        "warnings.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/scotland-connector/internal/store",
    visibility = ["//projects/scotland-connector:__subpackages__"],
    deps = [
        "//projects/scotland-connector/internal/aurora",
        "//projects/scotland-connector/internal/r2",
        "//projects/scotland-connector/internal/roadworks",
        "//projects/scotland-connector/internal/stars",
        "//projects/scotland-connector/internal/summits",
        "//projects/scotland-connector/internal/walks",
        "//projects/scotland-connector/internal/warnings",
    ],
)

go_test(
    name = "store_test",
    srcs = [
        "hills_test.go",
        "refresh_bench_test.go",
        "roadworks_test.go",
        "store_test.go",
        "summits_test.go",
        "walks_test.go",
        "warnings_test.go",
    ],
    data = glob(["testdata/**"]) + ["//projects/scotland-connector/internal/summits:snapshot_fixture"],
    embed = [":store"],
    embedsrcs = ["testdata/connector-sites.json"],
    deps = [
        "//projects/scotland-connector/internal/connector",
        "//projects/scotland-connector/internal/fixture",
        "//projects/scotland-connector/internal/r2",
        "//projects/scotland-connector/internal/roadworks",
        "//projects/scotland-connector/internal/summits",
        "//projects/scotland-connector/internal/verdict",
        "//projects/scotland-connector/internal/warnings",
    ],
)
