# gazelle:ignore

load("@rules_go//go:def.bzl", "go_library", "go_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

go_library(
    name = "evaluation",
    srcs = [
        "evaluation.go",
        "history.go",
        "profile.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/evaluation",
    visibility = ["//projects/factory/v2:__subpackages__"],
)

go_test(
    name = "evaluation_test",
    srcs = [
        "evaluation_test.go",
        "profile_test.go",
    ],
    embed = [":evaluation"],
)

exports_files(
    ["cg_summary.py"],
    visibility = [
        "//projects/factory/discord/render/evaluator:__pkg__",
        "//projects/home-cluster/platform/substrate/egress-scan/evaluator:__pkg__",
    ],
)

py_test(
    name = "cg_summary_test",
    srcs = [
        "cg_summary.py",
        "cg_summary_test.py",
    ],
    imports = ["."],
)
