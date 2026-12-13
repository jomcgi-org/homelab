load("@rules_go//go:def.bzl", "go_library")

go_library(
    name = "migrations",
    srcs = ["migrations.go"],
    embedsrcs = glob(["*.sql"]),
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/artifacts/migrations",
    visibility = ["//projects/factory:__subpackages__"],
)
