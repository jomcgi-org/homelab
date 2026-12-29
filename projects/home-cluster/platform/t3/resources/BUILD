load("//bazel/tools/pytest:defs.bzl", "py_test")

# The image audit renders this directory with kustomize
# (//projects/home-cluster/platform/image-audit:platform_images_test).
filegroup(
    name = "audit_manifests",
    srcs = glob(
        ["**"],
        exclude = [
            "BUILD",
            "BUILD.bazel",
            "relay_test.py",
        ],
    ),
    visibility = ["//projects/home-cluster/platform/image-audit:__pkg__"],
)

py_test(
    name = "relay_test",
    srcs = ["relay_test.py"],
    data = ["relay.yaml"],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
