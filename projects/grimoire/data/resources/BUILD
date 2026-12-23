# secret_init.py runs inside the grimoire-db-init Job (setup.yaml mounts it
# from a ConfigMap); it is not a Bazel target.
# gazelle:exclude secret_init.py

exports_files(
    [
        "grants.sql",
        "schema.sql",
    ],
    visibility = [
        "//projects/grimoire/api/grimoire:__pkg__",
        "//projects/grimoire/deploy:__pkg__",
    ],
)

filegroup(
    name = "manifests",
    srcs = [
        "database.yaml",
        "grants.sql",
        "issuer.sql",
        "issuer.yaml",
        "kustomization.yaml",
        "namespace-policy.yaml",
        "policy.yaml",
        "runtime.yaml",
        "schema.sql",
        "secret_init.py",
        "setup.yaml",
        "storage.yaml",
    ],
    visibility = [
        "//projects/grimoire/data:__pkg__",
        "//projects/home-cluster/platform/image-audit:__pkg__",
    ],
)

exports_files(
    ["policy.yaml"],
    visibility = [
        "//projects/grimoire/campaign/chart:__pkg__",
        "//projects/grimoire/corpus/chart:__pkg__",
        "//projects/home-cluster/platform/network-policy/tests:__pkg__",
    ],
)

exports_files(
    ["database.yaml"],
    visibility = [
        "//projects/grimoire/campaign/chart:__pkg__",
        "//projects/home-cluster/platform/backup-mirror/chart:__pkg__",
        "//projects/home-cluster/platform/cloudnative-pg/tests:__pkg__",
        "//projects/home-cluster/platform/image-audit:__pkg__",
    ],
)

# The chart tests check the Secrets their pods import against the claims.
exports_files(
    ["storage.yaml"],
    visibility = [
        "//projects/grimoire/campaign/chart:__pkg__",
        "//projects/grimoire/corpus/chart:__pkg__",
        "//projects/home-cluster/platform/backup-mirror/chart:__pkg__",
    ],
)

# The campaign chart test checks the ServiceAccounts its pods run as and the
# memory quota that its pods share with the database.
exports_files(
    [
        "namespace-policy.yaml",
        "runtime.yaml",
    ],
    visibility = ["//projects/grimoire/campaign/chart:__pkg__"],
)
