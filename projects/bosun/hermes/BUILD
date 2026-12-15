load("@aspect_rules_py//py:defs.bzl", "py_library")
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
        ":hermes",
        "@pip//pytest",
    ],
)

py_library(
    name = "hermes",
    srcs = [
        "__init__.py",
        "checkpoint.py",
    ],
    visibility = ["//:__subpackages__"],
)
