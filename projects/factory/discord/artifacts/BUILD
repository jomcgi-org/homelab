load("@rules_go//go:def.bzl", "go_library", "go_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")
load("//projects/factory/discord/libs:libs.bzl", "LIBS")

# The page of each template, frozen with house-3. The test of the render gate
# opens each one.
filegroup(
    name = "house_3_pages",
    srcs = glob(["house-3/*.html"]),
    visibility = ["//projects/factory/discord/gate:__pkg__"],
)

FROZEN_COPIES = {
    "//projects/factory/discord/libs:house/house-3.css": "//projects/shared/design-system/kit:kit.css",
    "//projects/factory/discord/libs:house/house-3.js": "//projects/shared/design-system/kit:kit.js",
    ":house-3/kit-words.json": "//projects/shared/design-system/kit:kit-words.json",
}

# house-3 is frozen. The first change of the built kit after the freeze removes
# this test and FROZEN_COPIES. The pins of sri_test then hold the style sheet and
# the script.
py_test(
    name = "frozen_copy_test",
    srcs = ["frozen_copy_test.py"],
    data = FROZEN_COPIES.keys() + FROZEN_COPIES.values(),
    env = {
        "BUILT": " ".join(["$(rootpath %s)" % label for label in FROZEN_COPIES.values()]),
        "FROZEN": " ".join(["$(rootpath %s)" % label for label in FROZEN_COPIES.keys()]),
    },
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
        "house-3/brief.md",
        "house-3/charts.html",
        "house-3/console.html",
        "house-3/decision.html",
        "house-3/explainer.html",
        "house-3/kit-words.json",
        "house-3/report.html",
        "house-3/templates.json",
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
        "//projects/factory/discord/libs:house/house-3.css",
        "//projects/factory/discord/libs:house/house-3.js",
        "//projects/factory/discord/libs:selftest/architecture.html",
    ],
    embed = [":artifacts"],
    env = {
        "HOUSE_CSS": "$(rootpath //projects/factory/discord/libs:house/house-3.css)",
        "HOUSE_JS": "$(rootpath //projects/factory/discord/libs:house/house-3.js)",
        # The files the service serves at /_lib/, to find the newest house-N.
        "LIB_NAMES": " ".join(LIBS.keys()),
        "SELFTEST_PAGE": "$(rootpath //projects/factory/discord/libs:selftest/architecture.html)",
    },
    deps = [
        "//projects/factory/broker/actorjwt",
        "//projects/factory/discord/turnplace",
    ],
)
