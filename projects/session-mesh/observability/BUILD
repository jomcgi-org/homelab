# gazelle:ignore

load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "observability_test",
    srcs = ["observability_test.py"],
    data = [
        "alerts.yaml",
        "dashboard.json",
        "//projects/session-mesh/control:srcs",
        "@promtool_3_15_1_linux_amd64//:binary",
    ],
    env = {"PROMTOOL": "$(rootpath @promtool_3_15_1_linux_amd64//:binary)"},
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = ["@pip//pyyaml"],
)
