load("@rules_go//go:def.bzl", "go_library", "go_test")

exports_files(
    [
        "client.go",
    ],
    visibility = ["//projects/factory/reviewer/specs:__pkg__"],
)

go_library(
    name = "github",
    srcs = [
        "app_comments.go",
        "broker_comments.go",
        "broker_quota.go",
        "broker_runs.go",
        "chart_publication.go",
        "checks.go",
        "client.go",
        "escapes.go",
        "etag.go",
        "pulls.go",
        "rate_limit.go",
        "recovery.go",
        "status.go",
        "tokens.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/github",
    visibility = ["//visibility:public"],
    deps = ["//projects/factory/connector/provenance"],
)

go_test(
    name = "github_test",
    srcs = [
        "app_comments_test.go",
        "broker_comments_test.go",
        "broker_quota_test.go",
        "chart_publication_test.go",
        "escapes_test.go",
        "github_test.go",
        "recovery_test.go",
        "status_test.go",
    ],
    embed = [":github"],
)
