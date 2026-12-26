load("@rules_go//go:def.bzl", "go_library", "go_test")
load("//projects/factory/discord/libs:libs.bzl", "LIBS")

# The page of each template, frozen with house-3. The test of the render gate
# opens each one.
filegroup(
    name = "house_3_pages",
    srcs = glob(["house-3/*.html"]),
    visibility = ["//projects/factory/discord/gate:__pkg__"],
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
