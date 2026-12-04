load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "intsecaudit",
    srcs = [
        "audit.go",
        "digest.go",
        "run.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/intsecaudit",
    visibility = ["//visibility:public"],
    deps = [
        "//projects/factory/connector/itsaplan",
        "//projects/factory/connector/kagent",
    ],
)

go_test(
    name = "intsecaudit_test",
    srcs = [
        "audit_test.go",
        "digest_test.go",
        "run_test.go",
    ],
    embed = [":intsecaudit"],
    deps = [
        "//projects/factory/connector/itsaplan",
        "//projects/factory/connector/kagent",
    ],
)
