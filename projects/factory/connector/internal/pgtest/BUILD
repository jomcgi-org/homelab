load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "pgtest",
    testonly = True,
    srcs = ["pgtest.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest",
    visibility = [
        "//projects/factory/connector:__subpackages__",
        "//projects/factory/discord/archive:__pkg__",
        "//projects/factory/discord/requests:__pkg__",
        "//projects/factory/observe:__pkg__",
        "//projects/trips/export:__pkg__",
        "//projects/trips/ingest:__pkg__",
    ],
    deps = [
        "//projects/factory/connector/migrations",
        "@com_github_lib_pq//:pq",
    ],
)

go_test(
    name = "pgtest_test",
    srcs = ["pgtest_test.go"],
    data = ["@postgres_test//:postgres"],
    embed = [":pgtest"],
)
