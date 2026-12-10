# Hand-managed targets:
# the checker is invoked as plain python3 from the CI "Format check" step against
# the full working tree (a sandboxed bazel test cannot list projects/* on RBE),
# so the test uses fixtures for project coverage and a declared README input.
# gazelle:exclude check_readme_structure.py
# gazelle:exclude check_readme_structure_test.py

load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_library(
    name = "check_readme_structure_lib",
    srcs = ["check_readme_structure.py"],
    imports = ["."],
)

py_test(
    name = "check_readme_structure_test",
    srcs = ["check_readme_structure_test.py"],
    data = ["//:README.md"],
    deps = [
        ":check_readme_structure_lib",
        "@pip//pytest",
    ],
)
