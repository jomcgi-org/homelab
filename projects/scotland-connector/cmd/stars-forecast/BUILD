load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "stars-forecast_lib",
    srcs = [
        "forecast.go",
        "main.go",
        "places.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/scotland-connector/cmd/stars-forecast",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/scotland-connector/internal/camping",
        "//projects/scotland-connector/internal/r2",
        "//projects/scotland-connector/internal/stars",
        "//projects/scotland-connector/internal/warnregion",
    ],
)

go_binary(
    name = "stars-forecast",
    embed = [":stars-forecast_lib"],
    visibility = ["//visibility:public"],
)

go_test(
    name = "stars-forecast_test",
    srcs = [
        "forecast_test.go",
        "places_test.go",
        "refresh_test.go",
        "region_test.go",
    ],
    embed = [":stars-forecast_lib"],
    deps = [
        "//projects/scotland-connector/internal/connector",
        "//projects/scotland-connector/internal/stars",
        "//projects/scotland-connector/internal/store",
    ],
)
