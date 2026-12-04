load("@rules_go//go:def.bzl", "go_library")

go_library(
    name = "selection",
    srcs = ["selection.go"],
    importpath = "github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/worker-retirement/selection",
    visibility = ["//visibility:public"],
    deps = [
        "@io_k8s_api//core/v1:core",
        "@io_k8s_apimachinery//pkg/apis/meta/v1:meta",
        "@io_k8s_apimachinery//pkg/types",
    ],
)
