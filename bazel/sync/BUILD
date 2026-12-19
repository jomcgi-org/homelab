# gazelle:ignore

load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_library(
    name = "sync_lib",
    srcs = [
        "__init__.py",
        "config.py",
        "engine.py",
        "go_overrides.py",
        "go_repo_config.py",
        "image_toml.py",
        "images_gen.py",
        "module_gen.py",
        "python_gen.py",
        "starlark.py",
    ],
    visibility = ["//:__subpackages__"],
)

py_test(
    name = "sync_test",
    srcs = ["sync_test.py"],
    data = ["bazel-sync"],
    deps = [":sync_lib"],
)
