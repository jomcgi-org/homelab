load("@rules_uv//uv:pip.bzl", "pip_compile")
load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["all.txt"],
    visibility = ["//visibility:public"],
)

pip_compile(
    name = "runtime",
    requirements_in = "//:pyproject.toml",
    requirements_overrides = "overrides.txt",
    requirements_txt = "runtime.txt",
    tags = ["no-remote"],  # Requires internet access, skip on remote executors
    universal = True,  # Generate cross-platform lock file (macOS + Linux)
)

pip_compile(
    name = "requirements.all",
    data = glob([
        "*.in",
        "*.txt",
    ]),
    requirements_in = "all.in",
    requirements_overrides = "overrides.txt",
    requirements_txt = "all.txt",
    tags = ["no-remote"],  # Requires internet access, skip on remote executors
    universal = True,  # Generate cross-platform lock file (macOS + Linux)
)

py_test(
    name = "pillow_floor_test",
    srcs = ["pillow_floor_test.py"],
    data = [
        "all.txt",
        "runtime.txt",
        "//:pyproject.toml",
    ],
    deps = ["@pip//packaging"],
)
