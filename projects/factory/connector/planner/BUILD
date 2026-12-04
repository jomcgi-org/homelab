load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "planner",
    srcs = [
        "fixverdict.go",
        "proposals.go",
        "schedule.go",
        "verdict.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/planner",
    visibility = ["//visibility:public"],
)

go_test(
    name = "planner_test",
    srcs = [
        "fixverdict_test.go",
        "proposals_test.go",
        "verdict_test.go",
    ],
    embed = [":planner"],
)

# The fix verdict model (../specs/fix_verdict.tla) anchors ClassifyFix here.
filegroup(
    name = "tla_anchored_srcs",
    srcs = glob(
        ["*.go"],
        exclude = ["*_test.go"],
    ),
    visibility = ["//projects/factory/connector/specs:__subpackages__"],
)
