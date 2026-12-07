load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["pre-receive"],
    visibility = ["//projects/factory/push-guard:__subpackages__"],
)

py_test(
    name = "guard_test",
    srcs = ["guard_test.py"],
    data = ["pre-receive"],
    deps = ["@pip//pytest"],
)

py_test(
    name = "reachable_blobs_test",
    srcs = ["reachable_blobs_test.py"],
    args = ["$(rootpath reachable_blobs_test.py)"],
    data = [
        "guard_test.py",
        "pre-receive",
    ],
)

py_test(
    name = "discovery_test",
    srcs = ["discovery_test.py"],
    data = [
        "canary.sh",
        "check-discovery",
        "release-discovery",
        "stage-discovery",
        "//projects/factory/chart:files/discovery_candidate.py",
    ],
    # release-discovery imports yaml when runpy loads it from data.
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",  # keep
    ],
)
