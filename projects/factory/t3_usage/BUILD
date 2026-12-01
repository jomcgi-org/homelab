# gazelle:exclude
load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_library(
    name = "reader",
    srcs = ["reader.py"],
    imports = ["."],
)

py_test(
    name = "t3_usage_test",
    srcs = ["reader_test.py"],
    deps = [
        ":reader",
        "@pip//pytest",
    ],
)
