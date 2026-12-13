load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "v2grants",
    srcs = ["store.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/broker/v2grants",
    visibility = ["//projects/factory/broker:__subpackages__"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/broker/auth",
        "//projects/factory/broker/relay",
        "@com_github_lib_pq//:pq",
    ],
)

go_test(
    name = "v2grants_test",
    srcs = ["fact12_test.go"],
    data = ["@postgres_test//:postgres"],
    embed = [":v2grants"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/broker/grant",
        "//projects/factory/broker/internal/fakes",
        "//projects/factory/broker/metrics",
        "//projects/factory/broker/relay",
        "//projects/factory/v2/artifacts/pgtest",
        "//projects/factory/v2/artifacts/store",
    ],
)
