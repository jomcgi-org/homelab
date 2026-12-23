load("@rules_go//go:def.bzl", "go_library", "go_test")

filegroup(
    name = "sql",
    srcs = glob(["*.sql"]),
    visibility = ["//projects/factory/tests/itsaplan:__pkg__"],
)

go_library(
    name = "migrations",
    srcs = [
        "migrations.go",
        "run.go",
    ],
    # A glob, so that a new migration needs no edit here. Without the keep
    # mark, Gazelle can write the file list back, and every migration PR
    # then edits it.
    embedsrcs = glob(["*.sql"]),  # keep
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/migrations",
    visibility = ["//visibility:public"],
)

go_test(
    name = "migrations_test",
    srcs = [
        "breaker_recovery_test.go",
        "decay_pilots_test.go",
        "embed_test.go",
        "factory_reader_test.go",
        "grants_test.go",
        "outbox_links_test.go",
        "retry_internal_test.go",
        "run_test.go",
        "storyboard_views_test.go",
    ],
    data = [
        ":sql",
        "//projects/home-cluster/platform/grafana/resources:runbooks/FactoryItsaplanOutage.json",
        "@postgres_test//:postgres",
    ],
    embed = [":migrations"],
    deps = ["//projects/factory/connector/internal/pgtest"],
)
