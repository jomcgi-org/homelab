load("@rules_python//python:defs.bzl", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_library(
    name = "checkpoint",
    srcs = ["checkpoint.py"],
    visibility = ["//projects/bosun:__subpackages__"],
)

py_test(
    name = "checkpoint_test",
    srcs = ["checkpoint_test.py"],
    deps = [
        ":checkpoint",
        "@pip//pytest",
    ],
)
