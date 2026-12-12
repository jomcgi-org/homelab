# gazelle:exclude check_doc_links.py
# gazelle:exclude check_doc_links_test.py

load("@aspect_rules_py//py:defs.bzl", "py_binary", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_library(
    name = "check_doc_links_lib",
    srcs = ["check_doc_links.py"],
    imports = ["."],
    deps = ["@pip//markdown_it_py"],
)

py_binary(
    name = "check_doc_links",
    srcs = ["check_doc_links.py"],
    deps = ["@pip//markdown_it_py"],
)

py_test(
    name = "check_doc_links_test",
    srcs = ["check_doc_links_test.py"],
    deps = [
        ":check_doc_links_lib",
        "@pip//pytest",
    ],
)
