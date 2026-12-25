# The shared stylesheet and script of the design system. Hand-maintained.
# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_binary", "js_library", "js_run_binary", "js_test")

js_library(
    name = "src",
    srcs = ["build.mjs"] + glob(["src/**"]),
    data = ["//projects/shared/design-system:house_css"],
)

js_binary(
    name = "build",
    data = [":src"],
    entry_point = "build.mjs",
)

js_run_binary(
    name = "kit",
    outs = [
        "kit.css",
        "kit.js",
    ],
    args = ["."],
    chdir = package_name(),
    tool = ":build",
)

# The rules of the source files and of the two built files.
js_test(
    name = "kit_test",
    data = [
        "kit.css",
        "kit.js",
        "test/rules.mjs",
        ":src",
    ] + glob(["pages/**"]),
    entry_point = "test/kit.test.mjs",
    env = {"BUILT_CSS": "$(rootpath kit.css)"},
)
