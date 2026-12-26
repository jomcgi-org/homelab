# Hand-maintained rules_js package.
# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_test")

STYLE = "//projects/factory/discord/hindsightview:static/app.css"

VIEWER = "//projects/factory/discord/cmd/bosun-hindsight-view"

# The pages of the real viewer in headless Chromium, with an invented store. The
# pictures are in the undeclared outputs of the test.
js_test(
    name = "pages_test",
    size = "large",
    data = [
        "fake.mjs",
        "//projects/shared/design-system/check",
        STYLE,
        VIEWER,
    ],
    entry_point = "pages.test.mjs",
    env = {"VIEWER": "$(rootpath %s)" % VIEWER},
    no_copy_to_bin = [STYLE],
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)
