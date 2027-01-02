# garage_init.py runs inside the garage-init Jobs (bootstrap.yaml mounts it
# from a ConfigMap); it is not a Bazel target.
# gazelle:exclude garage_init.py

load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    [
        "bootstrap.yaml",
        "claim-admission.yaml",
    ],
    visibility = ["//projects/shared/helm/factory-library/admission:__pkg__"],
)

filegroup(
    name = "backup_resources",
    srcs = [
        "bucket-owners.json",
        "garage_init.py",
        "network-policy.yaml",
    ],
    visibility = [
        "//projects/grimoire/data:__pkg__",
        "//projects/home-assistant/resources:__pkg__",
        "//projects/home-cluster/platform/authentik/resources:__pkg__",
        "//projects/home-cluster/platform/backup-mirror/chart:__pkg__",
        "//projects/home-manager/data:__pkg__",
        "//projects/roam/chart:__pkg__",
    ],
)

py_test(
    name = "garage_init_test",
    srcs = ["garage_init_test.py"],
    data = [
        "bootstrap.yaml",
        "bucket-owners.json",
        "garage.toml",
        "garage-snapshots.toml",
        "garage-snapshots.yaml",
        "garage_init.py",
        "network-policy.yaml",
        "//projects/factory:ARCHITECTURE.md",
        "//projects/factory/buckets/resources:discord.yaml",
        "//projects/factory/discord:server-agents.md",
        "//projects/home-assistant:README.md",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

exports_files(
    [
        "garage_init.py",
        "network-policy.yaml",
    ],
    visibility = [
        # reviewer_test.py checks Garage admits the goal audit clients and
        # that garage-init expires their bucket.
        "//projects/factory/chart:__pkg__",
        "//projects/home-cluster/platform/network-policy/tests:__pkg__",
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
    visibility = ["//projects/home-cluster/platform/image-audit:__pkg__"],
)

exports_files(
    ["garage.yaml"],
    visibility = [
        # recommender_test finds the container that the weekly report covers.
        "//projects/capacity-forecast/chart:__pkg__",
        "//projects/home-cluster/platform/priority:__pkg__",
    ],
)

exports_files(
    ["bucket-owners.json"],
    visibility = ["//bazel/helm/content_rules:__pkg__"],
)
