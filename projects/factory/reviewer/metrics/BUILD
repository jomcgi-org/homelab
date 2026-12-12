load("@aspect_rules_py//py:defs.bzl", "py_library")
load("@rules_go//go:def.bzl", "go_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

go_library(
    name = "metrics",
    srcs = ["metrics.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/reviewer/metrics",
    visibility = ["//visibility:public"],
    deps = ["@com_github_prometheus_client_golang//prometheus"],
)

# gazelle:python_library_naming_convention read_bursts

py_library(
    name = "read_bursts",
    srcs = ["read_bursts.py"],
    visibility = ["//:__subpackages__"],
)

py_test(
    name = "read_bursts_test",
    srcs = ["read_bursts_test.py"],
    deps = [":read_bursts"],
)
