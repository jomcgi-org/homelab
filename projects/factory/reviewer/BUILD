load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["INVARIANTS.yaml"],
    visibility = ["//projects/factory/preflight:__pkg__"],
)

exports_files(
    ["row_history.py"],
    visibility = ["//projects/factory/reviewer/image:__pkg__"],
)

py_test(
    name = "row_history_test",
    srcs = ["row_history_test.py"],
    deps = [
        ":reviewer",  # keep
        "//projects",
    ],
)

py_venv_binary(
    name = "row_history",
    srcs = ["row_history.py"],
    visibility = ["//:__subpackages__"],
    deps = ["@pip//pyyaml"],
)

py_library(
    name = "reviewer",
    srcs = ["row_history.py"],
    visibility = ["//:__subpackages__"],
    deps = ["@pip//pyyaml"],
)
