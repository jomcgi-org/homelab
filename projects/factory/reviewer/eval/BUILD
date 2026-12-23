load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:exclude mandoline.py
# gazelle:exclude score.py

py_test(
    name = "score_test",
    srcs = ["score_test.py"],
    data = [
        "cases.json",
        "score.py",
    ],
)

py_test(
    name = "mandoline_test",
    srcs = ["mandoline_test.py"],
    data = ["mandoline.py"],
    deps = ["@pip//pytest"],
)
