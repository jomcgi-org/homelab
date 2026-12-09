load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "admissionread",
    srcs = ["read.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/dispatch/internal/admissionread",
    visibility = ["//projects/factory/connector/dispatch:__pkg__"],
    deps = ["//projects/factory/connector/itsaplan"],
)

go_test(
    name = "admissionread_test",
    srcs = ["read_test.go"],
    embed = [":admissionread"],
    deps = ["//projects/factory/connector/itsaplan"],
)
