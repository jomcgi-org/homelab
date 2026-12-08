# gazelle:ignore
load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_library(
    name = "check_bundles_lib",
    srcs = ["check_bundles.py"],
    data = ["//projects/factory/reviewer/review:include_header.json"],
    imports = ["."],
)

py_test(
    name = "check_bundles_test",
    srcs = ["check_bundles_test.py"],
    data = [
        "//:docs/templates/ARCHITECTURE.md",
        "//:docs/templates/bundles.yaml",
        "//bazel/tools/ci",
        "//bazel/tools/format/invariants:check_invariants.py",
        "//projects/factory/reviewer/review:include_cases.json",
    ],
    deps = [
        ":check_bundles_lib",
        "@pip//pytest",
    ],
)

exports_files(
    ["check_bundles.py"],
    visibility = ["//bazel/tools/ci:__pkg__"],
)

# The preflight parser test compares its reader with PyYAML on this file.
exports_files(
    ["INVARIANTS.yaml"],
    visibility = ["//projects/factory/preflight:__pkg__"],
)
