load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "pillow_floor_test",
    srcs = ["pillow_floor_test.py"],
    data = [
        "//:pyproject.toml",
        "//:uv.lock",
    ],
    deps = ["@pip//packaging"],
)
