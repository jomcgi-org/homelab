# The shared React parts. Hand-maintained rules_js package.
# gazelle:ignore
# gazelle:exclude src
# gazelle:exclude test
load("@aspect_rules_js//js:defs.bzl", "js_library")
load("@npm//:defs.bzl", "npm_link_all_packages")
load("@npm//projects/shared/design-system/react:typescript/package_json.bzl", typescript_bin = "bin")
load("@npm//projects/shared/design-system/react:vitest/package_json.bzl", vitest_bin = "bin")
load("//projects/factory/discord/libs:libs.bzl", "LIBS")
load("//projects/shared/design-system/kit:blocks.bzl", "kit_block_test")

npm_link_all_packages(name = "node_modules")

# The package as an app links it from its package.json. rules_js looks for
# the name `pkg` and links it from the root package.
js_library(
    name = "pkg",
    srcs = glob(["src/**"]) + ["package.json"],
    visibility = ["//:__pkg__"],
    deps = [
        ":node_modules/@types/react",
        ":node_modules/react",
    ],
)

# Fails when the style differs from the pieces of the kit.
kit_block_test(
    name = "style_block_test",
    src = "src/parts.css",
)

js_library(
    name = "test_src",
    srcs = glob(["test/**"]) + [
        "tsconfig.json",
        "vitest.config.ts",
    ],
    deps = [
        ":node_modules/@types/react-dom",
        ":node_modules/react-dom",
        ":node_modules/vite",
        ":node_modules/vitest",
        ":pkg",
        "//projects/shared/design-system:sources",
        "//projects/shared/design-system/check:sources",
        "//projects/shared/design-system/kit:sources",
    ],
)

# The markup, the rules of the package and a Vite app that uses it.
vitest_bin.vitest_test(
    name = "test",
    args = [
        "run",
        "--exclude=**/*.browser.test.tsx",
    ],
    chdir = package_name(),
    data = [":test_src"],
)

typescript_bin.tsc_test(
    name = "typecheck",
    args = ["--noEmit"],
    chdir = package_name(),
    data = [
        ":test_src",
        "//projects/shared/design-system/check",
    ],
    include_transitive_types = True,
)

FONTS = {name: file for name, file in LIBS.items() if name.endswith(".woff2")}

# The picture of the parts beside the picture of the kit, and the draw of a
# figure, in headless Chromium. The sheet has a target of its own, with its own
# browser, so its tests can wait for a move. So do the answers, the unit plot and
# the table with the flow.
[vitest_bin.vitest_test(
    name = name,
    size = "medium",
    args = ["run"] + files,
    chdir = package_name(),
    data = [
        ":test_src",
        "//projects/shared/design-system/check",
    ] + FONTS.values(),
    env = {
        "FONT_FILES": " ".join(["%s=$(rootpath %s)" % font for font in FONTS.items()]),
        # The test starts in the folder of this package.
        "FONT_ROOT": "/".join([".."] * len(package_name().split("/"))),
    },
    no_copy_to_bin = FONTS.values(),
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
) for name, files in {
    "browser_test": [
        "pictures.browser",
        "story.browser",
    ],
    "answers_test": ["answers.browser"],
    "figures_test": ["figures.browser"],
    "sheet_test": ["sheet.browser"],
    "units_test": ["units.browser"],
    "part_test": ["part.browser"],
    "rows_test": ["rows.browser"],
    "table_test": ["table.browser"],
}.items()]
