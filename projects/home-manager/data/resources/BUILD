# store_init.py runs inside the home-manager-db-init Job (setup.yaml mounts it
# from a ConfigMap); it is not a Bazel Python target.
# gazelle:exclude store_init.py

filegroup(
    name = "manifests",
    srcs = glob(
        ["**"],
        exclude = [
            "BUILD",
            "BUILD.bazel",
        ],
    ),
    visibility = [
        "//projects/home-cluster/platform/image-audit:__pkg__",
        "//projects/home-manager/data:__pkg__",
    ],
)

exports_files(
    ["policy.yaml"],
    visibility = ["//projects/home-cluster/platform/network-policy/tests:__pkg__"],
)

exports_files(
    ["database.yaml"],
    visibility = ["//projects/home-cluster/platform/cloudnative-pg/tests:__pkg__"],
)
