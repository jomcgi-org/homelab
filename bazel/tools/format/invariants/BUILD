# gazelle:exclude check_invariants.py
# gazelle:exclude check_invariants_test.py

load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["check_invariants.py"],
    visibility = [
        "//bazel/tools/ci:__pkg__",
        "//bazel/tools/format/document_bundles:__pkg__",
    ],
)

py_library(
    name = "check_invariants_lib",
    srcs = ["check_invariants.py"],
    imports = ["."],
    deps = ["@pip//pyyaml"],
)

py_venv_binary(
    name = "check_invariants",
    srcs = ["check_invariants.py"],
    main = "check_invariants.py",
    deps = ["@pip//pyyaml"],
)

py_test(
    name = "check_invariants_test",
    srcs = ["check_invariants_test.py"],
    deps = [
        ":check_invariants_lib",
        "@pip//pytest",
    ],
)
