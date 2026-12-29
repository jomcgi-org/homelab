# gazelle:ignore

load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

filegroup(
    name = "oracle_inputs",
    srcs = ["BUILD"] + glob(["*.go"]),
    visibility = ["//projects/session-mesh/envoy-module/evaluator:__pkg__"],
)

go_library(
    name = "bench_lib",
    srcs = [
        "fixture.go",
        "main.go",
        "soak.go",
        "streams.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/session-mesh/benchmarks",
    deps = [
        "//projects/session-mesh/proto/mesh/v1:meshv1",
        "@io_nhooyr_websocket//:websocket",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//types/known/timestamppb",
        "@org_golang_google_protobuf//types/known/wrapperspb",
    ],
)

go_binary(
    name = "mesh-bench",
    embed = [":bench_lib"],
    visibility = ["//visibility:public"],
)

go_test(
    name = "bench_test",
    size = "small",
    srcs = [
        "bench_test.go",
        "metrics_parse_test.go",
        "metrics_test.go",
    ],
    embed = [":bench_lib"],
    deps = ["//projects/factory/v2/evaluation"],
)

go_test(
    name = "loopback_test",
    size = "medium",
    testonly = False,  # envoy-module/evaluator:layer carries it
    srcs = [
        "loopback_test.go",
        "metrics_test.go",
    ],
    # The measured numbers are in the log of a passing run too.
    args = ["-test.v"],
    data = [
        "//projects/session-mesh/control:release_tar",
        "//projects/session-mesh/deploy/bench/chart:baseline.yaml",
        "//projects/session-mesh/envoy-module:libmesh_envoy",
        "@envoy_proxy_test_bin//:binary",
        "@otp_ubuntu2204_amd64//:Install",
        "@otp_ubuntu2204_amd64//:otp",
    ],
    embed = [":bench_lib"],
    env = {
        "BASELINE": "$(rootpath //projects/session-mesh/deploy/bench/chart:baseline.yaml)",
        "ENVOY_BINARY": "$(rootpath @envoy_proxy_test_bin//:binary)",
        "MESH_MODULE": "$(rootpath //projects/session-mesh/envoy-module:libmesh_envoy)",
        "OTP_INSTALL": "$(rootpath @otp_ubuntu2204_amd64//:Install)",
        "RELEASE_TAR": "$(rootpath //projects/session-mesh/control:release_tar)",
    },
    rundir = ".",
    target_compatible_with = [
        "@platforms//os:linux",
        "@platforms//cpu:x86_64",
    ],
    visibility = ["//projects/session-mesh/envoy-module/evaluator:__pkg__"],
)

sh_test(
    name = "release_test",
    size = "medium",
    srcs = ["release_test.sh"],
    args = [
        "$(rootpath @otp_ubuntu2204_amd64//:Install)",
        "$(rootpath //projects/session-mesh/control:release_tar)",
        "$(rootpath @envoy_proxy_test_bin//:binary)",
        "$(rootpath :mesh-bench)",
        "$(rootpath //projects/session-mesh/deploy/bench/chart:metrics.exs)",
        "$(rootpath //projects/session-mesh/deploy/bench/chart:overlay.tpl)",
        "$(rootpath //projects/session-mesh/deploy/bench/chart:baseline.yaml)",
    ],
    data = [
        ":mesh-bench",
        "//projects/session-mesh/control:release_tar",
        "//projects/session-mesh/deploy/bench/chart:baseline.yaml",
        "//projects/session-mesh/deploy/bench/chart:metrics.exs",
        "//projects/session-mesh/deploy/bench/chart:overlay.tpl",
        "@envoy_proxy_test_bin//:binary",
        "@otp_ubuntu2204_amd64//:Install",
        "@otp_ubuntu2204_amd64//:otp",
    ],
)

py_test(
    name = "record_test",
    srcs = [
        "record.py",
        "record_test.py",
    ],
)
