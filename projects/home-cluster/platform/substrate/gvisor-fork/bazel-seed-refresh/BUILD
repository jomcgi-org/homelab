load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:exclude prune_external.py
# gazelle:exclude prune_external_test.py

exports_files(
    [
        "bazel-warm.sh",
        "prune_external.py",
    ],
    visibility = ["//bazel/tools/ci:__pkg__"],
)

py_test(
    name = "prune_external_test",
    srcs = [
        "prune_external.py",
        "prune_external_test.py",
    ],
    imports = ["."],
    deps = ["@pip//pytest"],
)
