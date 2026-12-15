load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "store",
    srcs = [
        "review.go",
        "store.go",
        "work_item.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/artifacts/store",
    visibility = [
        "//projects/factory/broker:__subpackages__",
        "//projects/factory/v2/artifacts:__subpackages__",
    ],
    deps = ["@com_github_lib_pq//:pq"],
)

go_test(
    name = "store_test",
    srcs = [
        "review_test.go",
        "store_test.go",
        "work_item_test.go",
    ],
    data = ["@postgres_test//:postgres"],
    embed = [":store"],
    deps = [
        "//projects/factory/v2/artifacts/pgtest",
        "@com_github_lib_pq//:pq",
    ],
)
