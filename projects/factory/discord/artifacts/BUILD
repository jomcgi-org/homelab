load("@bazel_skylib//rules:copy_file.bzl", "copy_file")
load("@rules_go//go:def.bzl", "go_library", "go_test")
load("//projects/factory/discord/libs:libs.bzl", "LIBS")

exports_files(
    [
        "examples/comparison.html",
        "examples/explainer.html",
        "examples/report.html",
        "template.html",
    ],
    visibility = ["//projects/factory/discord/libs:__pkg__"],
)

# The class names and the states of the kit of this commit, for the page lint.
copy_file(
    name = "kit_words",
    src = "//projects/shared/design-system/kit:kit-words.json",
    out = "kit-words.json",
)

go_library(
    name = "artifacts",
    srcs = [
        "artifacts.go",
        "gate.go",
        "kit_lint.go",
        "limits.go",
        "lint.go",
        "mcp.go",
        "s3.go",
        "share.go",
    ],
    embedsrcs = [
        "brief.md",
        "examples/comparison.html",
        "examples/explainer.html",
        "examples/report.html",
        "kit-words.json",
        "template.html",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/discord/artifacts",
    visibility = ["//visibility:public"],
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/discord/turnplace",
        "@org_golang_x_net//html",
    ],
)

go_test(
    name = "artifacts_test",
    srcs = [
        "artifacts_test.go",
        "gate_test.go",
        "kit_lint_test.go",
        "limits_test.go",
        "lint_test.go",
        "place_test.go",
        "share_test.go",
        "sigv4_test.go",
    ],
    data = [
        "//projects/factory/discord/libs:selftest/architecture.html",
        "//projects/shared/design-system/kit:pages",
    ],
    embed = [":artifacts"],
    env = {
        "KIT_PAGES": "$(rootpaths //projects/shared/design-system/kit:pages)",
        # The files the service serves at /_lib/, to find the newest house-N.
        "LIB_NAMES": " ".join(LIBS.keys()),
        "SELFTEST_PAGE": "$(rootpath //projects/factory/discord/libs:selftest/architecture.html)",
    },
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/discord/turnplace",
    ],
)

# The brief for the templates of the kit. The kit tests it, and nothing embeds
# it yet.
exports_files(
    ["brief-house-3.md"],
    visibility = ["//projects/shared/design-system/kit:__pkg__"],
)
