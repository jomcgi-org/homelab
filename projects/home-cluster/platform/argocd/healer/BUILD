load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")
load("//bazel/tools/oci:go_image.bzl", "go_image")

go_library(
    name = "healer_lib",
    srcs = ["main.go"],
    importpath = "github.com/jomcgi/homelab/projects/home-cluster/platform/argocd/healer",
    visibility = ["//visibility:private"],
)

go_binary(
    name = "healer",
    embed = [":healer_lib"],
    pure = "on",
    static = "on",
    visibility = ["//visibility:public"],
)

go_image(
    name = "image",
    binary = ":healer",
    repository = "ghcr.io/jomcgi/homelab/projects/home-cluster/platform/argocd/healer",
)

go_test(
    name = "healer_test",
    srcs = ["main_test.go"],
    embed = [":healer_lib"],
)
