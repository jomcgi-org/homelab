load("//bazel/tools/pytest:defs.bzl", "py_test")

# A standalone script: scheduled agents and sessions run digest.py on the
# wrapper's telemetry JSONL. It needs only the Python standard library.
# gazelle:ignore

exports_files(["digest.py"])

py_test(
    name = "digest_test",
    srcs = ["digest_test.py"],
    data = ["digest.py"],
    deps = ["@pip//pytest"],
)
