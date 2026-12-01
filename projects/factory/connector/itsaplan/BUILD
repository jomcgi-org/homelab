load("@rules_go//go:def.bzl", "go_library", "go_test")

exports_files(["delivered_issue_usage.sql"])

filegroup(
    name = "delivered_usage_report",
    srcs = [
        "delivered_issue_usage.sql",
        "import_run_usage.sql",
        "report-delivered-usage.sh",
        "//projects/factory/connector/store:export_run_usage.sql",
    ],
    visibility = ["//projects/factory/tests/itsaplan:__pkg__"],
)

go_library(
    name = "itsaplan",
    srcs = [
        "areas.go",
        "client.go",
        "criteria.go",
        "decision.go",
        "deferred.go",
        "human_gate.go",
        "intsec.go",
        "renovate.go",
        "requests.go",
        "review.go",
        "status.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/itsaplan",
    visibility = ["//visibility:public"],
    deps = [
        "@com_github_yuin_goldmark//:goldmark",
        "@com_github_yuin_goldmark//ast",
        "@com_github_yuin_goldmark//text",
        "@org_golang_x_net//html",
    ],
)

go_test(
    name = "itsaplan_test",
    srcs = [
        "areas_test.go",
        "client_test.go",
        "decision_test.go",
        "deferred_test.go",
        "review_test.go",
        "status_test.go",
    ],
    embed = [":itsaplan"],
)
