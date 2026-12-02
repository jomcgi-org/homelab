load("@rules_go//go:def.bzl", "go_library", "go_test")

# prepare_councils.py is a manual generator for councils.json. It needs
# GIS libraries that the build does not carry.
# gazelle:exclude prepare_councils.py

go_library(
    name = "warnregion",
    srcs = ["warnregion.go"],
    embedsrcs = ["councils.json"],
    importpath = "github.com/jomcgi/homelab/projects/scotland-connector/internal/warnregion",
    visibility = ["//projects/scotland-connector:__subpackages__"],
)

go_test(
    name = "warnregion_test",
    srcs = ["warnregion_test.go"],
    embed = [":warnregion"],
)
