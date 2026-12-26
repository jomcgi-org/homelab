# The site data snapshot and release fence (HOME-209): copies each section's
# source objects from R2 into the site before a deploy, and keeps an older
# deploy from replacing a newer release. Hand-maintained.
# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_binary", "js_image_layer", "js_library", "js_test")

js_library(
    name = "hikes_freshness",
    srcs = [
        "hikes-freshness.d.mts",
        "hikes-freshness.mjs",
    ],
    visibility = ["//projects/jomcgi-site/web:__pkg__"],
)

js_library(
    name = "broken_rule",
    srcs = ["broken-rule.mjs"],
    deps = ["//projects/factory-storyboard:web_schema"],
)

js_library(
    name = "stars_summary",
    srcs = [
        "stars-summary.d.mts",
        "stars-summary.mjs",
    ],
    visibility = [
        "//projects/jomcgi-site/check:__pkg__",
        "//projects/jomcgi-site/web:__pkg__",
    ],
)

js_library(
    name = "hikes_page_src",
    srcs = [
        "hikes-page.mjs",
        "snapshot.mjs",
    ],
    visibility = ["//projects/jomcgi-site/web:__pkg__"],
    deps = [
        ":broken_rule",
        ":hikes_freshness",
        ":stars_summary",
        ":trip_snapshot",
        "//projects/factory-storyboard:web_schema",
    ],
)

js_library(
    name = "snapshot_inputs",
    srcs = [
        "hikes-page.mjs",
        "snapshot.mjs",
        "sources.json",
    ],
    visibility = [
        "//projects/jomcgi-site/check:__pkg__",
        "//projects/jomcgi-site/web:__pkg__",
    ],
    deps = [
        ":broken_rule",
        ":hikes_freshness",
        ":stars_summary",
        ":trip_snapshot",
        "//projects/factory-storyboard:web_schema",
    ],
)

js_binary(
    name = "snapshot",
    data = [
        "fence.mjs",
        "hikes-page.mjs",
        "snapshot.mjs",
        "sources.json",
        "trips.mjs",
        ":broken_rule",
        ":hikes_freshness",
        ":stars_summary",
        "//projects/factory-storyboard:web_schema",
    ],
    entry_point = "main.mjs",
)

js_image_layer(
    name = "layers",
    binary = ":snapshot",
    root = "/app",
    visibility = ["//projects/jomcgi-site:__pkg__"],
)

js_test(
    name = "snapshot_test",
    data = [
        "snapshot.mjs",
        "sources.json",
        "trips.mjs",
        ":broken_rule",
        ":stars_summary",
        "//projects/factory-storyboard:web_schema",
    ],
    entry_point = "snapshot.test.mjs",
)

# Runs the job's entry point against a stub network.
js_test(
    name = "keep_last_story_test",
    data = [
        "fence.mjs",
        "main.mjs",
        ":broken_rule",
        ":snapshot_inputs",
        "//projects/factory-storyboard:web_schema",
    ],
    entry_point = "keep-last-story.test.mjs",
)

js_test(
    name = "hikes_page_test",
    data = [
        "hikes-page.mjs",
        "snapshot.mjs",
        ":broken_rule",
        ":hikes_freshness",
        ":stars_summary",
        ":trip_snapshot",
        "//projects/factory-storyboard:web_schema",
    ],
    entry_point = "hikes-page.test.mjs",
)

js_test(
    name = "fence_test",
    data = ["fence.mjs"],
    entry_point = "fence.test.mjs",
)

js_library(
    name = "trip_snapshot",
    srcs = ["trips.mjs"],
    visibility = ["//projects/jomcgi-site/web:__pkg__"],
)
