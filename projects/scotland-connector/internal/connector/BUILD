load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "connector",
    srcs = [
        "aurora.go",
        "check.go",
        "connector.go",
        "hills.go",
        "light.go",
        "outlook.go",
        "plan.go",
        "summits.go",
        "trip.go",
        "warnings.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/scotland-connector/internal/connector",
    visibility = ["//projects/scotland-connector:__subpackages__"],
    deps = [
        "//projects/scotland-connector/internal/astro",
        "//projects/scotland-connector/internal/aurora",
        "//projects/scotland-connector/internal/stars",
        "//projects/scotland-connector/internal/summits",
        "//projects/scotland-connector/internal/verdict",
        "//projects/scotland-connector/internal/walks",
        "//projects/scotland-connector/internal/warnings",
    ],
)

go_test(
    name = "connector_test",
    srcs = [
        "bench_test.go",
        "connector_test.go",
        "diversity_test.go",
        "hills_cache_test.go",
        "hills_test.go",
        "light_solver_test.go",
        "light_test.go",
        "outlook_test.go",
        "summits_test.go",
        "warnings_interval_test.go",
        "warnings_test.go",
    ],
    data = ["//projects/scotland-connector/internal/summits:snapshot_fixture"],
    embed = [":connector"],
    deps = [
        "//projects/scotland-connector/internal/astro",
        "//projects/scotland-connector/internal/fixture",
        "//projects/scotland-connector/internal/stars",
        "//projects/scotland-connector/internal/summits",
        "//projects/scotland-connector/internal/verdict",
        "//projects/scotland-connector/internal/walks",
        "//projects/scotland-connector/internal/warnings",
    ],
)
