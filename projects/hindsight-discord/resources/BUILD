# keys.py runs inside the hindsight-keys Jobs (secrets.yaml mounts it from a
# ConfigMap), and preflight.py inside the hindsight-preflight Sync hook
# (hindsight.yaml). Neither is a Bazel target.
# bindings.py is a Hindsight extension, loaded inside the API image.
# gazelle:exclude bindings.py
# gazelle:exclude keys.py
# gazelle:exclude preflight.py

exports_files(
    ["secrets.yaml"],
    visibility = ["//projects/factory/db:__pkg__"],
)

filegroup(
    name = "keys_resources",
    srcs = [
        "bindings.py",
        "hindsight.yaml",
        "keys.py",
        "kustomization.yaml",
        "network-policy.yaml",
        "patches/local-embeddings.yaml",
        "patches/local-ranking.yaml",
        "preflight.py",
        "secrets.yaml",
        "storage.yaml",
    ],
    visibility = [
        "//projects/hindsight:__pkg__",
        "//projects/hindsight-discord:__pkg__",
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

# recommender_test finds the container whose request the weekly report covers.
exports_files(
    ["hindsight.yaml"],
    visibility = ["//projects/capacity-forecast/chart:__pkg__"],
)
