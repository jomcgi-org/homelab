# The shared stylesheet and script of the design system. Hand-maintained.
# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_binary", "js_library", "js_run_binary", "js_test")
load("//projects/factory/discord/libs:libs.bzl", "LIBS")
load(":blocks.bzl", "kit_block_test")

js_library(
    name = "src",
    srcs = ["build.mjs"] + glob(["src/**"]),
    data = ["//projects/shared/design-system:roles_css"],
)

js_binary(
    name = "build",
    data = [":src"],
    entry_point = "build.mjs",
)

# kit-words.json has the class names and the states that the page lint of the
# artifact service knows.
js_run_binary(
    name = "kit",
    outs = [
        "kit.css",
        "kit.js",
        "kit-words.json",
    ],
    args = ["."],
    chdir = package_name(),
    tool = ":build",
    visibility = [
        "//projects/factory/discord/artifacts:__pkg__",
        "//projects/factory/discord/gate:__pkg__",
        "//projects/live-app:__pkg__",
    ],
)

# The times and the curves that a site copies into its own package.
js_library(
    name = "site_motion",
    srcs = ["src/pieces/motion.css"],
    visibility = ["//projects/jomcgi-site/web:__pkg__"],
)

# The command that writes a marked block. kit_block_test runs it.
js_library(
    name = "blocks",
    srcs = ["blocks.mjs"],
    visibility = ["//projects:__subpackages__"],
    deps = [":src"],
)

# A reader of the kit has this test in its own package (README.md, "Blocks").
kit_block_test(
    name = "fixture_block_test",
    src = "test/block/page.css",
)

# The page of the test of the render gate.
exports_files(
    ["pages/report-text.html"],
    visibility = ["//projects/factory/discord/gate:__pkg__"],
)

filegroup(
    name = "pages",
    srcs = glob(["pages/*.html"]),
    visibility = ["//projects/factory/discord/artifacts:__pkg__"],
)

# The React package reads the sources, the table of states and the rules of the
# test files. Its test also asserts that no file here imports it.
js_library(
    name = "sources",
    srcs = ["README.md"] + glob([
        "*.mjs",
        "inline/**",
        "pages/**",
        "src/**",
        "test/**",
    ]),
    visibility = ["//projects/shared/design-system/react:__pkg__"],
    deps = [":src"],
)

# The rules of the source files. The test of an app theme finds a typed colour
# with them.
js_library(
    name = "source_rules",
    srcs = ["test/rules.mjs"],
    visibility = ["//projects/grimoire/web/friends:__pkg__"],
)

# A new source, page or test file needs no edit here. All the test files of a
# target run in one process, so they share one browser. One file opens each page
# many times, so it has a target of its own.
OWN_LOOK_TEST = "test/own-look.browser.test.mjs"

BROWSER_TESTS = {
    "kit_browser_test": glob(
        ["test/*.browser.test.mjs"],
        exclude = [OWN_LOOK_TEST],
    ),
    "own_look_browser_test": [OWN_LOOK_TEST],
}

TESTS = glob(
    ["test/*.test.mjs"],
    exclude = ["test/*.browser.test.mjs"],
)

TEST_FILES = [
    "inline.mjs",
    "kit-words.json",
    "kit.css",
    "kit.js",
    ":blocks",
    ":src",
    "//:node_modules/prettier",
    "//projects/shared/design-system:t3_bridge",
    "//projects/shared/design-system:tools",
] + glob([
    "inline/**",
    "pages/**",
    "test/**",
])

NODE_TEST = [
    "--test",
    "--test-isolation=none",
]

# The text that a model gets with the templates. brief.test.mjs reads it.
BRIEF = "//projects/factory/discord/artifacts:brief-house-3.md"

# The rules of the source files and of the two built files.
js_test(
    name = "kit_test",
    args = ["$(rootpath %s)" % file for file in TESTS[1:]],
    data = TEST_FILES + [BRIEF],
    entry_point = TESTS[0],
    env = {"BUILT_CSS": "$(rootpath kit.css)"},
    no_copy_to_bin = [BRIEF],
    node_options = NODE_TEST,
)

EDGE_VALUES = "//projects/home-cluster/platform/edge/chart:values.yaml"

FONTS = {name: file for name, file in LIBS.items() if name.endswith(".woff2")}

# The pages and the pieces in headless Chromium. One process runs each file in
# turn, so a target has the long time limit.
[js_test(
    name = name,
    size = "medium",
    timeout = "long",
    args = ["$(rootpath %s)" % file for file in files[1:]],
    data = TEST_FILES + [
        EDGE_VALUES,
        "//projects/shared/design-system/check",
    ] + FONTS.values(),
    entry_point = files[0],
    env = {
        "BUILT_CSS": "$(rootpath kit.css)",
        "FONT_FILES": " ".join(["%s=$(rootpath %s)" % font for font in FONTS.items()]),
    },
    no_copy_to_bin = [EDGE_VALUES] + FONTS.values(),
    node_options = NODE_TEST,
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
) for name, files in BROWSER_TESTS.items()]
