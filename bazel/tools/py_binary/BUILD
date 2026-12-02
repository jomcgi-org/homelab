load("@bazel_skylib//rules:build_test.bzl", "build_test")
load(":defs.bzl", "py_venv_binary")

py_venv_binary(
    name = "fixture",
    srcs = ["fixture.py"],
)

build_test(
    name = "default_main_test",
    targets = [":fixture"],
)
