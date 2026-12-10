load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "restore_test",
    size = "medium",
    srcs = ["restore_test.py"],
    data = [
        "hub-dump.sh",
        "hub-references.sql",
        "inventory.sql",
        "restore.sh",
        "//projects/grimoire/data/resources:grants.sql",
        "//projects/grimoire/data/resources:schema.sql",
        "@postgres_test//:postgres",
    ],
    env = {
        "GRANTS_SQL": "$(rootpath //projects/grimoire/data/resources:grants.sql)",
        "SCHEMA_SQL": "$(rootpath //projects/grimoire/data/resources:schema.sql)",
        "HUB_DUMP_SH": "$(rootpath hub-dump.sh)",
        # The hub dump job ran the same inventory.sql.
        "HUB_INVENTORY_SQL": "$(rootpath inventory.sql)",
        "HUB_REFERENCES_SQL": "$(rootpath hub-references.sql)",
        "INVENTORY_SQL": "$(rootpath inventory.sql)",
        "RESTORE_SH": "$(rootpath restore.sh)",
    },
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = ["@pip//pytest"],
)

filegroup(
    name = "manifests",
    srcs = [
        "inventory.sql",
        "kustomization.yaml",
        "migration.sh",
        "migration-check-cronjob.yaml",
        "object-copy-cronjob.yaml",
        "recovery.yaml",
        "restore.sh",
        "restore-cronjob.yaml",
    ],
    visibility = [
        "//projects/grimoire/data:__pkg__",
        "//projects/home-cluster/platform/image-audit:__pkg__",
    ],
)
