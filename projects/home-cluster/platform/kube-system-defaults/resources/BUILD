load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "coredns_test",
    srcs = ["coredns_test.py"],
    data = glob(["*.yaml"]),
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
