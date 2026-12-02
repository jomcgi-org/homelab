load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:resolve py sampler //projects/hikes/ukv:ukv

py_library(
    name = "ukv",
    srcs = ["sampler.py"],
    imports = ["."],
)

py_test(
    name = "sampler_test",
    srcs = ["sampler_test.py"],
    data = ["//projects/scotland-connector/internal/summits:snapshot_fixture"],
    deps = [
        ":ukv",
        "@pip//pytest",
    ],
)
