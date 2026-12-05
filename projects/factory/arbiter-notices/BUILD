load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# The worker is also the importable module exercised by the fixture.
# gazelle:exclude reconcile.py
# gazelle:resolve py reconcile //projects/factory/arbiter-notices:reconcile

exports_files([
    "README.md",
    "factory-arbiter-notices.service",
    "factory-arbiter-notices.timer",
])

# keep
py_library(
    name = "reconcile",
    srcs = ["reconcile.py"],
    imports = ["."],
    deps = ["@pip//boto3"],
)

py_test(
    name = "reconcile_test",
    srcs = ["reconcile_test.py"],
    deps = [
        "//projects/factory/arbiter-notices:reconcile",
        "@pip//pytest",
    ],
)
