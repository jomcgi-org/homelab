# The design tokens, their gates and their generators. Hand-maintained.
# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_library", "js_test")

# The token block for a page that takes it as one file.
exports_files(
    ["tokens/survey/roles.css"],
    visibility = [
        "//projects/ate-ci-runner-docs/site:__pkg__",
        "//projects/clinical-calc/web:__pkg__",
    ],
)

# The theme of the images that Bosun and the alert relay post in Discord, and of
# the diagrams of the ate-ci-runner documentation.
exports_files(
    [
        "tokens/survey/mermaid.json",
        "tokens/survey/tokens.flat.json",
        "tokens/survey/vega-lite.json",
    ],
    visibility = [
        "//projects/ate-ci-runner-docs/site:__pkg__",
        "//projects/factory/alert-relay:__pkg__",
        "//projects/factory/discord/render:__pkg__",
    ],
)

js_library(
    name = "tools",
    srcs = [
        "tools/checks.mjs",
        "tools/colour.mjs",
        "tools/emit.mjs",
        "tools/gates.mjs",
        "tools/search.mjs",
        "tools/solve.mjs",
        "tools/solver.mjs",
    ],
    visibility = ["//projects/shared/design-system/kit:__pkg__"],
)

# The test of the React package asserts that no file here imports it.
js_library(
    name = "sources",
    srcs = ["seed.json"] + glob([
        "tokens/**",
        "tools/**",
    ]),
    visibility = ["//projects/shared/design-system/react:__pkg__"],
)

# The files that projects/roam copies into its guidance and its proof widget.
js_library(
    name = "roam_tokens",
    srcs = glob(["tokens/survey/roam-*"]),
    visibility = ["//projects/roam:__pkg__"],
)

# The colours that a site copies into its own package.
js_library(
    name = "site_palette",
    srcs = ["tokens/survey/astryx-palette.css"],
    visibility = [
        "//projects/factory-landing/web:__pkg__",
        "//projects/jomcgi-site/web:__pkg__",
    ],
)

# The steps of the focal hue that a site with an amount copies into its package.
js_library(
    name = "site_ramp",
    srcs = ["tokens/survey/focal-ramp.css"],
    visibility = ["//projects/jomcgi-site/web:__pkg__"],
)

# The font stacks that a site copies into its own package.
js_library(
    name = "site_fonts",
    srcs = ["seed.json"],
    visibility = ["//projects/jomcgi-site/web:__pkg__"],
)

# The colour pairs that an Astryx theme copies into its own package.
js_library(
    name = "theme_pairs",
    srcs = ["tokens/survey/astryx-theme.json"],
    visibility = ["//projects/grimoire/web/friends:__pkg__"],
)

# The colour maths, one bad value for each gate, the names of the site palette,
# the ramp of the focal hue and the contrast of the theme pairs.
js_test(
    name = "selftest",
    data = [
        ":site_palette",
        ":site_ramp",
        ":theme_pairs",
        ":tools",
    ],
    entry_point = "tools/selftest.mjs",
)

# Fails when a checked-in token misses the floor of a hard gate.
js_test(
    name = "gates_test",
    args = ["--check"],
    data = [
        "tokens/tokens.json",
        ":tools",
    ],
    entry_point = "tools/gates.mjs",
)

# Fails when a colour table of the visuals guide differs from the tokens.
js_test(
    name = "guide_test",
    data = [
        "tokens/tokens.json",
        "tools/guide.mjs",
        ":tools",
        "//:docs/visuals.md",
    ],
    entry_point = "tools/guide.test.mjs",
    no_copy_to_bin = ["//:docs/visuals.md"],
)

# Fails when a file in tokens/ differs from a fresh run, or has no generator.
js_test(
    name = "drift_test",
    data = [
        "seed.json",
        ":tools",
    ] + glob(["tokens/**"]),
    entry_point = "tools/drift.mjs",
)

# The token block that the kit and home-manager join into their stylesheets.
js_library(
    name = "roles_css",
    srcs = ["tokens/survey/roles.css"],
    visibility = [
        "//projects/home-manager/web:__pkg__",
        "//projects/shared/design-system/kit:__pkg__",
    ],
)

# The bridge that the kit joins into a chat frame, and the values that its test
# measures on the grounds of the host.
js_library(
    name = "t3_bridge",
    srcs = [
        "tokens/survey/t3-bridge.css",
        "tokens/tokens.json",
    ],
    visibility = ["//projects/shared/design-system/kit:__pkg__"],
)
