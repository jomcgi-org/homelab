load("@aspect_rules_py//py:defs.bzl", "py_library")

exports_files(
    ["INVARIANTS.yaml"],
    visibility = [
        "//projects:__pkg__",
        "//projects/factory/preflight:__pkg__",
    ],
)

py_library(
    name = "bosun",
    srcs = ["__init__.py"],
    visibility = ["//:__subpackages__"],
)
