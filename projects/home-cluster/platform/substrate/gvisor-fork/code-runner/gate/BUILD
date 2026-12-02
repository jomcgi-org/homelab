# gazelle:ignore
# The linked sources compile the Engine pool into the runner gate.
load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "gate_lib",
    srcs = [
        "ateclient.go",
        "config.go",
        "gate.go",
        "main.go",
        "metrics.go",
        "pool.go",
        "router.go",
        "tls.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/home-cluster/platform/substrate/egress-scan/gate/ateapi",
        "@com_github_prometheus_client_golang//prometheus",
        "@com_github_prometheus_client_golang//prometheus/collectors",
        "@com_github_prometheus_client_golang//prometheus/promhttp",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
    ],
)

go_binary(
    name = "gate",
    embed = [":gate_lib"],
    pure = "on",
    static = "on",
    visibility = ["//projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/image:__pkg__"],
)

go_test(
    name = "gate_test",
    srcs = ["main_test.go"],
    embed = [":gate_lib"],
)
