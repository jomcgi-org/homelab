load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["policies.yaml"],
    visibility = ["//projects/home-cluster/platform/edge/chart:__pkg__"],
)

py_test(
    name = "route_hostnames_test",
    srcs = ["route_hostnames_test.py"],
    args = ["$(rootpath route_hostnames_test.py)"],
    data = [
        "policies.yaml",
        "//projects/home-cluster/platform/edge-tunnel/resources:route.yaml",
        "//projects/home-cluster/platform/edge/chart",
        "@multitool//tools/helm",
    ],
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
