load("@aspect_rules_py//py:defs.bzl", "py_library")
load("@bazel_skylib//:bzl_library.bzl", "bzl_library")
load("@bazel_skylib//rules:build_test.bzl", "build_test")
load(":defs.bzl", "py_venv_binary")

py_venv_binary(
    name = "fixture",
    srcs = ["fixture.py"],
    visibility = ["//:__subpackages__"],
)

build_test(
    name = "default_main_test",
    targets = [":fixture"],
)

bzl_library(
    name = "defs",
    srcs = ["defs.bzl"],
    visibility = ["//visibility:public"],
    deps = ["@aspect_rules_py//py/private/py_venv:defs"],
)

py_library(
    name = "py_binary",
    srcs = ["fixture.py"],
    visibility = ["//:__subpackages__"],
)
