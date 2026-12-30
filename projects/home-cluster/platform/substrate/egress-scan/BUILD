load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")
load("//bazel/tools/oci:go_image.bzl", "go_image")

exports_files(["experiment.yaml"])

# experiment.yaml gives this file to an experiment. The rest judges it.
exports_files(
    ["scan.go"],
    visibility = ["//projects/home-cluster/platform/substrate/egress-scan/evaluator:__pkg__"],
)

filegroup(
    name = "oracle_inputs",
    srcs = glob(
        ["*.go"],
        exclude = ["scan.go"],
    ),
    visibility = ["//projects/home-cluster/platform/substrate/egress-scan/evaluator:__pkg__"],
)

filegroup(
    name = "oracle_tests",
    srcs = glob(["*_test.go"]),
    visibility = ["//projects/home-cluster/platform/substrate/egress-scan/evaluator:__pkg__"],
)

go_library(
    name = "egress-scan_lib",
    srcs = [
        "detectors.go",
        "labels.go",
        "main.go",
        "metrics.go",
        "scan.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan",
    visibility = ["//projects/home-cluster/platform/substrate/egress-scan/evaluator:__pkg__"],
    deps = [
        "//projects/home-cluster/platform/substrate/egress-scan/detect",
        "//projects/home-cluster/platform/substrate/egress-scan/detect/betterleaks",
        "//projects/home-cluster/platform/substrate/egress-scan/detect/gitleaks",
        "@com_github_envoyproxy_go_control_plane_envoy//service/auth/v3:auth",
        "@com_github_envoyproxy_go_control_plane_envoy//type/v3:type",
        "@com_github_prometheus_client_golang//prometheus",
        "@com_github_prometheus_client_golang//prometheus/promhttp",
        "@org_golang_google_genproto_googleapis_rpc//status",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//health",
        "@org_golang_google_grpc//health/grpc_health_v1",
    ],
)

go_binary(
    name = "egress-scan",
    embed = [":egress-scan_lib"],
    pure = "on",
    static = "on",
    visibility = ["//visibility:public"],
)

go_image(
    name = "image",
    binary = ":egress-scan",
    # The registry name predates the move to home-cluster; keep it.
    repository = "ghcr.io/jomcgi/homelab/projects/platform-factory/substrate/egress-scan",
)

go_test(
    name = "egress-scan_test",
    srcs = [
        "labels_test.go",
        "llm_body_test.go",
        "oracle_test.go",
        "scan_test.go",
    ],
    data = ["//projects/home-cluster/platform/substrate/egress-scan/detect/betterleaks:extra_rules.toml"],
    embed = [":egress-scan_lib"],
    deps = [
        "//projects/home-cluster/platform/substrate/egress-scan/detect",
        "//projects/home-cluster/platform/substrate/egress-scan/detect/betterleaks",
        "//projects/home-cluster/platform/substrate/egress-scan/detect/detecttest",
        "//projects/home-cluster/platform/substrate/egress-scan/evaluator/cachegrind",
        "@com_github_betterleaks_betterleaks_v2//config",
        "@com_github_betterleaks_betterleaks_v2//report",
        "@com_github_betterleaks_betterleaks_v2//scan",
        "@com_github_envoyproxy_go_control_plane_envoy//config/core/v3:core",
        "@com_github_envoyproxy_go_control_plane_envoy//service/auth/v3:auth",
        "@com_github_envoyproxy_go_control_plane_envoy//type/v3:type",
        "@com_github_prometheus_client_golang//prometheus",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_protobuf//types/known/structpb",
    ],
)
