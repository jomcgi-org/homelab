load("//bazel/tools/pytest:defs.bzl", "py_test")

# secret_init.py runs inside the secret-init Job (secret-init.yaml mounts it
# from a ConfigMap); it is not a Bazel target.
# gazelle:exclude secret_init.py

py_test(
    name = "backup_test",
    srcs = ["backup_test.py"],
    data = [
        "backup-key-wait.yaml",
        "kustomization.yaml",
        "network-policy.yaml",
        "//projects/factory/buckets/resources:backup_resources",
        "//projects/home-cluster/platform/garage/resources:backup_resources",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

exports_files(
    ["network-policy.yaml"],
    visibility = ["//projects/home-cluster/platform/network-policy/tests:__pkg__"],
)

# The image audit renders this directory with kustomize
# (//projects/home-cluster/platform/image-audit:platform_images_test).
filegroup(
    name = "audit_manifests",
    srcs = glob(
        ["**"],
        exclude = [
            "BUILD",
            "BUILD.bazel",
        ],
    ),
    visibility = ["//projects/home-cluster/platform/image-audit:__pkg__"],
)
