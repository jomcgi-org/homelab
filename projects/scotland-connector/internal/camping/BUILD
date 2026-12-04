load("@rules_go//go:def.bzl", "go_library", "go_test")

# prepare.py is a manual generator for boundaries.json.gz. It needs
# GIS libraries that the build does not carry.
# gazelle:exclude prepare.py

go_library(
    name = "camping",
    srcs = ["camping.go"],
    embedsrcs = ["boundaries.json.gz"],
    importpath = "github.com/jomcgi/homelab/projects/scotland-connector/internal/camping",
    visibility = ["//projects/scotland-connector:__subpackages__"],
)

go_test(
    name = "camping_test",
    srcs = ["camping_test.go"],
    embed = [":camping"],
)
