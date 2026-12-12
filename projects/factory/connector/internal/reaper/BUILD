load("@rules_go//go:def.bzl", "go_library", "go_test")

# The package sources, for the spec drift check: specs/tla-manifest.toml
# anchors symbols here, and //bazel/tla:drift.py reads their callees.
filegroup(
    name = "tla_anchored_srcs",
    srcs = glob(
        ["*.go"],
        exclude = ["*_test.go"],
    ),
    visibility = ["//projects/factory/connector/internal/reaper/specs:__pkg__"],
)

go_library(
    name = "reaper",
    srcs = [
        "capacity.go",
        "census.go",
        "crashed.go",
        "lease.go",
        "protect.go",
        "reaper.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/internal/reaper",
    visibility = ["//projects/factory/connector:__subpackages__"],
    deps = [
        "@com_github_prometheus_client_golang//prometheus",
        "@io_k8s_api//core/v1:core",
        "@io_k8s_apimachinery//pkg/api/errors",
        "@io_k8s_apimachinery//pkg/apis/meta/v1:meta",
        "@io_k8s_apimachinery//pkg/types",
        "@io_k8s_client_go//kubernetes/typed/core/v1:core",
        "@org_golang_google_protobuf//encoding/protowire",
    ],
)

go_test(
    name = "reaper_test",
    srcs = [
        "capacity_test.go",
        "census_test.go",
        "crashed_test.go",
        "lease_test.go",
        "protect_test.go",
        "reaper_test.go",
    ],
    data = [
        "//projects/factory/connector/internal/reaper/specs:model_inputs",
        "@postgres_test//:postgres",
    ],
    embed = [":reaper"],
    deps = [
        "//projects/factory/connector/internal/pgtest",
        "//projects/factory/connector/migrations",
        "//projects/home-cluster/platform/substrate/worker-retirement/selection",
        "@com_github_prometheus_client_golang//prometheus",
        "@com_github_prometheus_client_golang//prometheus/testutil",
        "@io_k8s_api//core/v1:core",
        "@io_k8s_apimachinery//pkg/api/errors",
        "@io_k8s_apimachinery//pkg/apis/meta/v1:meta",
        "@io_k8s_apimachinery//pkg/runtime",
        "@io_k8s_client_go//kubernetes/fake",
        "@io_k8s_client_go//kubernetes/typed/core/v1:core",
        "@io_k8s_client_go//rest",
        "@io_k8s_client_go//testing",
        "@org_golang_google_protobuf//encoding/protowire",
    ],
)
