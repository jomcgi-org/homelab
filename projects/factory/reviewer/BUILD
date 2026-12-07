load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["INVARIANTS.yaml"],
    visibility = ["//projects/factory/preflight:__pkg__"],
)

py_test(
    name = "row_history_test",
    srcs = [
        "row_history.py",
        "row_history_test.py",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
