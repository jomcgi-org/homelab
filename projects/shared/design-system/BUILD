# The design tokens, their gates and their generators. Hand-maintained.
# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_library", "js_test")

# The theme of the images that Bosun posts in Discord.
exports_files(
    [
        "tokens/survey/mermaid.json",
        "tokens/survey/tokens.flat.json",
        "tokens/survey/vega-lite.json",
    ],
    visibility = ["//projects/factory/discord/render:__pkg__"],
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

# The files that projects/roam copies into its guidance and its proof widget.
js_library(
    name = "roam_tokens",
    srcs = glob(["tokens/survey/roam-*"]),
    visibility = ["//projects/roam:__pkg__"],
)

# The colour maths, and one bad value for each gate.
js_test(
    name = "selftest",
    data = [":tools"],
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

# The token block that the kit joins into its stylesheet.
js_library(
    name = "roles_css",
    srcs = ["tokens/survey/roles.css"],
    visibility = ["//projects/shared/design-system/kit:__pkg__"],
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
