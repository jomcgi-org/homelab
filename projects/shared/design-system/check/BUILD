# Hand-maintained rules_js package.
# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_library", "js_test")
load("@npm//:defs.bzl", "npm_link_all_packages")

npm_link_all_packages(name = "node_modules")

EDGE_VALUES = "//projects/home-cluster/platform/edge/chart:values.yaml"

INTER = "@discord_lib_inter//:files/inter-latin-wght-normal.woff2"

js_library(
    name = "check",
    srcs = [
        "browser.mjs",
        "check.mjs",
        "page-tools.mjs",
        "policy.mjs",
    ],
    visibility = ["//projects:__subpackages__"],
    deps = [
        ":node_modules/@sparticuz/chromium",
        ":node_modules/playwright-core",
    ],
)

# The test of the React package asserts that no file here imports it.
js_library(
    name = "sources",
    srcs = glob(["*.mjs"]) + ["package.json"],
    visibility = ["//projects/shared/design-system/react:__pkg__"],
)

# A clean page, and one planted fault for each check, in headless Chromium.
js_test(
    name = "check_test",
    size = "medium",
    data = [
        "cli.mjs",
        "fixture.mjs",
        ":check",
        EDGE_VALUES,
        INTER,
    ],
    entry_point = "check.test.mjs",
    env = {"INTER_FONT": "$(rootpath %s)" % INTER},
    no_copy_to_bin = [
        EDGE_VALUES,
        INTER,
    ],
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)
