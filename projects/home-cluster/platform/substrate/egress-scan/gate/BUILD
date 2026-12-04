load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

# The package sources, for the spec drift check: specs/tla-manifest.toml
# anchors symbols here, and //bazel/tla:drift.py reads their callees.
filegroup(
    name = "tla_anchored_srcs",
    srcs = glob(
        ["*.go"],
        exclude = ["*_test.go"],
    ),
    visibility = ["//projects/home-cluster/platform/substrate/egress-scan/gate/specs:__pkg__"],
)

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
    importpath = "github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/gate",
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
    visibility = ["//projects/home-cluster/platform/substrate/egress-scan/gate/image:__pkg__"],
)

go_test(
    name = "gate_test",
    size = "small",
    srcs = [
        "bench_test.go",
        "fake_test.go",
        "gate_test.go",
        "pool_replay_test.go",
        "pool_test.go",
        "tls_test.go",
    ],
    data = ["//projects/home-cluster/platform/substrate/egress-scan/gate/specs:model_inputs"],
    embed = [":gate_lib"],
    deps = [
        "//projects/home-cluster/platform/substrate/egress-scan/gate/ateapi",
        "@com_github_prometheus_client_golang//prometheus/testutil",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_grpc//test/bufconn",
        "@org_golang_google_protobuf//proto",
        "@org_golang_google_protobuf//types/known/timestamppb",
    ],
)
