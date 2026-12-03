load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "hikes-writer_lib",
    srcs = [
        "catalogue.go",
        "forecast.go",
        "hills.go",
        "main.go",
        "roadworks.go",
        "sepa.go",
        "transport.go",
        "ukv.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/scotland-connector/cmd/hikes-writer",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/scotland-connector/internal/astro",
        "//projects/scotland-connector/internal/camping",
        "//projects/scotland-connector/internal/r2",
        "//projects/scotland-connector/internal/summits",
        "//projects/scotland-connector/internal/walks",
        "//projects/scotland-connector/internal/warnregion",
        "@com_github_batchatco_go_native_netcdf//netcdf",
        "@com_github_google_uuid//:uuid",
        "@com_github_parquet_go_parquet_go//:parquet-go",
        "@org_golang_x_net//html",
    ],
)

go_binary(
    name = "hikes-writer",
    embed = [":hikes-writer_lib"],
    visibility = ["//projects/hikes:__pkg__"],
)

go_test(
    name = "hikes-writer_test",
    srcs = [
        "region_test.go",
        "roadworks_test.go",
        "sepa_test.go",
        "transport_test.go",
        "ukv_test.go",
        "writer_test.go",
    ],
    data = glob(["testdata/**"]),
    embed = [":hikes-writer_lib"],
    deps = [
        "//projects/scotland-connector/internal/fixture",
        "//projects/scotland-connector/internal/r2",
        "//projects/scotland-connector/internal/summits",
        "//projects/scotland-connector/internal/walks",
        "@com_github_batchatco_go_native_netcdf//netcdf",
        "@com_github_batchatco_go_native_netcdf//netcdf/api",
        "@com_github_batchatco_go_native_netcdf//netcdf/util",
        "@com_github_parquet_go_parquet_go//:parquet-go",
    ],
)
