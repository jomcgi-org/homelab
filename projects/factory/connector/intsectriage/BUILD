load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "intsectriage",
    srcs = [
        "dependabot.go",
        "run.go",
        "triage.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/intsectriage",
    visibility = ["//visibility:public"],
    deps = [
        "//projects/factory/connector/intsecaudit",
        "//projects/factory/connector/itsaplan",
        "//projects/factory/connector/kagent",
    ],
)

go_test(
    name = "intsectriage_test",
    srcs = [
        "dependabot_test.go",
        "run_test.go",
        "triage_test.go",
    ],
    embed = [":intsectriage"],
    deps = [
        "//projects/factory/connector/itsaplan",
        "//projects/factory/connector/kagent",
    ],
)
