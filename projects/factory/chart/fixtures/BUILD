load("@aspect_rules_py//py:defs.bzl", "py_binary", "py_library")

# The plans are inputs to runpy, not independent Bazel Python modules.
# gazelle:ignore
exports_files(
    glob(
        [
            "*.py",
            "*.json",
        ],
        exclude = ["bundle.py"],
    ),
    visibility = ["//projects/factory/chart:__pkg__"],
)

py_library(
    name = "bundle",
    srcs = ["bundle.py"],
    visibility = ["//projects/factory/chart:__pkg__"],
    deps = ["@pip//pyyaml"],
)

py_binary(
    name = "build_bundle",
    srcs = ["bundle.py"],
    main = "bundle.py",
    visibility = ["//projects/factory/chart:__pkg__"],
    deps = ["@pip//pyyaml"],
)
