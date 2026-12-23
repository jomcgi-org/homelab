load("@bazel_skylib//:bzl_library.bzl", "bzl_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files([
    "codex.bzl",
    "fixture.bzl",
])

py_test(
    name = "integration_test",
    size = "large",
    srcs = ["integration_test.py"],
    data = [
        "HOME-801_fixture.sql",
        "HOME-802_fixture.sql",
        "deferred.test.ts",
        "delivery-outcome-assertions.sql",
        "delivery-outcome-backfill.sql",
        "rated-outcomes-fixture.sql",
        "reader.test.ts",
        "token-usage.test.ts",
        "upserts.test.ts",
        "//projects/factory/chart:deferred_adapter",
        "//projects/factory/chart:files/leaderboard.sql",
        "//projects/factory/connector/itsaplan:delivered_usage_report",
        "//projects/factory/connector/migrations:sql",
        "//projects/factory/tests/itsaplan/decisionprobe",
        "//projects/factory/tests/itsaplan/migrationlist",
        "@factory_codex_binary//:usr/local/bin/codex",
        "@itsaplan_test//:runtime/bin/bun",
        "@itsaplan_test//:upstream.tar.gz",
        "@postgres_test//:postgres",
    ],
    env = {
        "DECISION_PROBE": "$(rootpath //projects/factory/tests/itsaplan/decisionprobe)",
        "MIGRATION_LIST": "$(rootpath //projects/factory/tests/itsaplan/migrationlist)",
        "READER_CODEX": "$(rootpath @factory_codex_binary//:usr/local/bin/codex)",
        "BUN_BIN": "$(rootpath @itsaplan_test//:runtime/bin/bun)",
        "ITSAPLAN_ARCHIVE": "$(rootpath @itsaplan_test//:upstream.tar.gz)",
    },
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = ["@pip//pytest"],
)

bzl_library(
    name = "codex",
    srcs = ["codex.bzl"],
    visibility = ["//visibility:public"],
)

bzl_library(
    name = "fixture",
    srcs = ["fixture.bzl"],
    visibility = ["//visibility:public"],
)
