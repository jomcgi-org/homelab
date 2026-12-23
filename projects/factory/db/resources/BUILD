# secret_init.py runs inside the factory-db Jobs (setup.yaml mounts it from a
# ConfigMap); it is not a Bazel target.
# gazelle:exclude secret_init.py

filegroup(
    name = "provisioning_resources",
    srcs = [
        "cluster.yaml",
        "network-policy.yaml",
        "secret_init.py",
        "setup.yaml",
        "store.json",
    ],
    visibility = ["//projects/factory/db:__pkg__"],
)

exports_files(
    ["network-policy.yaml"],
    visibility = ["//projects/home-cluster/platform/network-policy/tests:__pkg__"],
)

exports_files(
    ["cluster.yaml"],
    visibility = [
        "//projects/home-cluster/platform/backup-mirror/chart:__pkg__",
        "//projects/home-cluster/platform/image-audit:__pkg__",
        "//projects/home-cluster/platform/priority:__pkg__",
    ],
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
    visibility = [
        "//projects/factory/db:__pkg__",
        "//projects/home-cluster/platform/image-audit:__pkg__",
    ],
)
