# Hand-maintained rules_js app.
# gazelle:ignore
# gazelle:exclude hub
# gazelle:exclude src
load("@aspect_rules_js//js:defs.bzl", "js_binary", "js_library", "js_run_binary", "js_test")
load("@bazel_skylib//rules:build_test.bzl", "build_test")
load("@bazel_skylib//rules:copy_file.bzl", "copy_file")
load("@npm//:defs.bzl", "npm_link_all_packages")
load("@npm//projects/jomcgi-site/web:typescript/package_json.bzl", typescript_bin = "bin")
load("@npm//projects/jomcgi-site/web:vitest/package_json.bzl", vitest_bin = "bin")

npm_link_all_packages(name = "node_modules")

# hub/ keeps the files this site took from the retired hub frontend
# (HOME-262), at the same paths they had in that frontend. These are build
# inputs: posts, figures, the leaderboard snapshot, SEO data and icons.
# The hub home page source is an input of the home-built check.
js_library(
    name = "hub_site_inputs",
    srcs = glob(
        ["hub/src/lib/public/posts/**"],
        exclude = ["**/*.test.js"],
    ) + [
        "hub/src/lib/manifest.js",
        "hub/src/lib/public/llm-leaderboard/leaderboard.json",
        "hub/src/lib/public/llm-leaderboard/model.d.ts",
        "hub/src/lib/public/llm-leaderboard/model.js",
        "hub/src/lib/public/seo.js",
        "hub/src/lib/server/markdown.js",
        "hub/src/routes/public/+page.svelte",
        "hub/static/apple-touch-icon.png",
        "hub/static/favicon.svg",
        "hub/static/joe-grey.png",
    ],
)

# The original hub pages, for the HOME-207 parity tests only. The production
# build never reads them.
js_library(
    name = "hub_migration_sources",
    srcs = glob(["hub/src/routes/public/engineering/diagrams/*.svelte"]) + [
        "hub/src/lib/cache-headers.js",
        "hub/src/lib/public/components/Seo.svelte",
        "hub/src/lib/public/fcstory/data/trace.js",
        "hub/src/lib/public/fcstory/metrics.js",
        "hub/src/lib/public/seo.js",
        "hub/src/routes/public/app/llm-leaderboard/+page.svelte",
        "hub/src/routes/public/engineering/+page.svelte",
        "hub/src/routes/public/engineering/diagrams/index.js",
        "hub/src/routes/public/engineering/engineering-data.js",
        "hub/src/routes/public/scotland/+page.svelte",
        "hub/src/routes/public/scotland/marketplace.json/+server.js",
        "hub/src/routes/public/scotland/policy-data.js",
        "hub/src/routes/public/scotland/scotland-data.js",
        "hub/src/routes/public/slop/+page.svelte",
        "package.json",
    ],
)

js_library(
    name = "headers",
    srcs = ["public/_headers"],
    visibility = ["//projects/jomcgi-site/check:__pkg__"],
)

js_library(
    name = "redirects",
    srcs = ["public/_redirects"],
    visibility = ["//projects/jomcgi-site/check:__pkg__"],
)

js_library(
    name = "budget_lib",
    srcs = ["budget.mjs"],
    visibility = ["//projects/jomcgi-site/check:__pkg__"],
)

js_library(
    name = "src",
    # Every HTML file, so the page-registry test sees each one in the sandbox.
    srcs = glob(
        [
            "**/*.html",
            "public/**",
            "src/**",
        ],
        exclude = [
            "dist/**",
            "node_modules/**",
            "src/**/*.test.tsx",
            "src/factory/test-fixtures.ts",
            "src/setup.ts",
        ],
    ) + [
        "blog-content.d.mts",
        "blog-content.mjs",
        "browser.mjs",
        "build.mjs",
        "factory-fixtures.ts",
        "machine-readable.d.mts",
        "machine-readable.mjs",
        "package.json",
        "site-inputs.d.mts",
        "site-inputs.mjs",
        "tsconfig.json",
        "vite.config.ts",
    ],
    deps = [
        ":hub_site_inputs",
        ":node_modules/@astryxdesign/charts",
        ":node_modules/@astryxdesign/core",
        ":node_modules/@astryxdesign/theme-neutral",
        ":node_modules/@homelab/design-system-react",
        ":node_modules/@sparticuz/chromium",
        ":node_modules/@stylexjs/stylex",
        ":node_modules/@sveltejs/vite-plugin-svelte",
        ":node_modules/maplibre-gl",
        ":node_modules/marked",
        ":node_modules/react",
        ":node_modules/react-dom",
        ":node_modules/svelte",
        ":node_modules/vite",
        "//projects/factory-storyboard:web_schema",
        "//projects/jomcgi-site/check:redirects",
        "//projects/jomcgi-site/data:hikes_freshness",
        "//projects/jomcgi-site/data:stars_summary",
    ],
)

# Vite build, then each page's server-rendered HTML written into its entry.
js_binary(
    name = "build_site",
    data = [":src"],
    entry_point = "build.mjs",
)

js_run_binary(
    name = "build",
    srcs = [":src"],
    chdir = package_name(),
    out_dirs = ["dist"],
    tool = ":build_site",
    visibility = [
        "//projects/jomcgi-site:__pkg__",
        "//projects/jomcgi-site/check:__pkg__",
    ],
)

build_test(
    name = "build_test",
    targets = [":build"],
)

# Requires the Factory entry and caps each page's initial JS at 500 KiB gzipped.
js_test(
    name = "budget_test",
    args = [
        "$(rootpath :build)",
        "factory/index.html",
    ],
    data = [":build"],
    entry_point = "budget.mjs",
)

js_test(
    name = "factory_built_test",
    args = ["$(rootpath :build)"],
    data = [
        ":build",
        ":node_modules/happy-dom",
    ],
    entry_point = "factory-built.test.mjs",
)

# Fails on an empty root, a missing post, or missing manifest titles/sections.
js_test(
    name = "prerendered_test",
    args = ["$(rootpath :build)"],
    data = [
        "budget.mjs",
        "home-built.mjs",
        ":build",
        ":hub_site_inputs",
        ":node_modules/happy-dom",
        ":src",
    ],
    entry_point = "prerendered.mjs",
)

# Hydration, lazy portrait loading, interaction and axe with real CSS colour
# contrast on the built home page, in Chromium (HOME-206).
js_test(
    name = "home_browser_test",
    size = "medium",
    args = ["$(rootpath :build)"],
    data = [
        ":build",
        ":node_modules/@sparticuz/chromium",
        ":node_modules/axe-core",
        ":node_modules/playwright",
        ":src",
    ],
    entry_point = "home-browser.mjs",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

js_library(
    name = "preview_shots",
    srcs = ["preview-shots.mjs"],
    deps = ["//projects/jomcgi-site/check:redirects"],
)

# The main pages under the shared page check (HOME-2653). The faults must equal
# house-faults.json. The undeclared outputs have one PNG for each page and state.
js_test(
    name = "house_browser_test",
    size = "medium",
    args = [
        "$(rootpath :build)",
        "projects/factory-storyboard/fixtures",
    ],
    data = [
        "house-faults.json",
        "house-faults.mjs",
        "house-pages.mjs",
        "house-stars.mjs",
        "writable-copy.mjs",
        ":build",
        ":preview_shots",
        "//projects/factory-storyboard:web_fixtures",
        "//projects/jomcgi-site/data:snapshot_inputs",
        "//projects/shared/design-system/check",
    ],
    entry_point = "house-browser.mjs",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

# The not-found page as a list of links, and the CV on paper, in Chromium
# (HOME-2735). The colours of the first paint (HOME-2771).
js_test(
    name = "small_pages_browser_test",
    size = "medium",
    args = ["$(rootpath :build)"],
    data = [
        ":build",
        ":preview_shots",
        "//projects/shared/design-system/check",
    ],
    entry_point = "small-pages-browser.mjs",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

# The marks of the states on the built Factory pages, in Chromium (HOME-2680).
js_test(
    name = "factory_browser_test",
    size = "medium",
    args = [
        "$(rootpath :build)",
        "projects/factory-storyboard/fixtures",
    ],
    data = [
        "factory-variants.mjs",
        ":build",
        ":node_modules/axe-core",
        ":preview_shots",
        "//projects/factory-storyboard:web_fixtures",
        "//projects/shared/design-system/check",
    ],
    entry_point = "factory-browser.mjs",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

# The issue sheet over the built Factory pages, in Chromium (HOME-2711).
js_test(
    name = "factory_sheet_browser_test",
    size = "medium",
    args = [
        "$(rootpath :build)",
        "projects/factory-storyboard/fixtures",
    ],
    data = [
        "factory-ages.mjs",
        ":build",
        ":preview_shots",
        "//projects/factory-storyboard:web_fixtures",
        "//projects/shared/design-system/check",
    ],
    entry_point = "factory-sheet-browser.mjs",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

# Each chapter of the homelab walkthrough and each state that a control of it
# opens, at three widths, in Chromium (HOME-2698).
js_test(
    name = "walkthrough_browser_test",
    size = "medium",
    args = [
        "$(rootpath :build)",
        "projects/factory-storyboard/fixtures",
    ],
    data = [
        ":build",
        ":preview_shots",
        "//projects/factory-storyboard:web_fixtures",
        "//projects/shared/design-system/check",
    ],
    entry_point = "walkthrough-browser.mjs",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

# The index of the blog and the frame of a post, in Chromium (HOME-2745).
js_test(
    name = "blog_browser_test",
    size = "medium",
    args = [
        "$(rootpath :build)",
        "projects/factory-storyboard/fixtures",
    ],
    data = [
        "site-inputs.mjs",
        ":build",
        ":hub_site_inputs",
        ":preview_shots",
        "//projects/factory-storyboard:web_fixtures",
        "//projects/shared/design-system/check",
    ],
    entry_point = "blog-browser.mjs",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

# The rules of house-faults.json, and faults planted in an invented site.
js_test(
    name = "house_pages_test",
    size = "medium",
    data = [
        "house-faults.mjs",
        "house-pages.mjs",
        ":preview_shots",
        "//projects/shared/design-system/check",
    ],
    entry_point = "house-pages.test.mjs",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

# The local preview's screenshot step (HOME-877): arguments, the loopback
# server, failure exit codes and cleanup on a signal, on an invented site.
js_test(
    name = "preview_shots_test",
    size = "medium",
    data = [
        ":node_modules/@sparticuz/chromium",
        ":node_modules/playwright",
        ":preview_shots",
    ],
    entry_point = "preview-shots.test.mjs",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

js_test(
    name = "marketplace_test",
    args = ["$(rootpath :build)"],
    data = [
        ":build",
    ],
    entry_point = "marketplace.test.mjs",
)

js_library(
    name = "hub_fixture",
    srcs = ["hub-fixture.mjs"],
    deps = [":hub_migration_sources"],
)

# Checks the emitted pages and routes, not just the source React trees.
js_test(
    name = "scotland_built_test",
    args = ["$(rootpath :build)"],
    data = [
        "budget.mjs",
        ":build",
        ":hub_fixture",
        ":node_modules/axe-core",
        ":node_modules/happy-dom",
        "//projects/jomcgi-site/edge:migration_routes",
        "//projects/scotland-connector/plugin:scotland_trips_skill",
    ],
    entry_point = "scotland-built.test.mjs",
)

js_test(
    name = "hikes_built_test",
    args = ["$(rootpath :build)"],
    data = [
        "budget.mjs",
        "writable-copy.mjs",
        ":build",
        ":node_modules/happy-dom",
        "//projects/jomcgi-site/data:hikes_page_src",
    ],
    entry_point = "hikes-built.test.mjs",
)

# Check the built leaderboard and its deferred snapshot/code boundary.
js_test(
    name = "leaderboard_built_test",
    args = ["$(rootpath :build)"],
    data = [
        "budget.mjs",
        ":build",
        ":node_modules/axe-core",
        ":node_modules/happy-dom",
        ":src",
    ],
    entry_point = "leaderboard-built.mjs",
)

js_test(
    name = "leaderboard_browser_test",
    size = "medium",
    args = ["$(rootpath :build)"],
    data = [
        "budget.mjs",
        "leaderboard-built.mjs",
        ":build",
        ":node_modules/@sparticuz/chromium",
        ":node_modules/axe-core",
        ":node_modules/happy-dom",
        ":node_modules/playwright",
        ":src",
    ],
    entry_point = "leaderboard-browser.mjs",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

# The homelab page, the removed docs pages and the redirects from /docs.
js_test(
    name = "homelab_built_test",
    args = ["$(rootpath :build)"],
    data = [
        "public/_redirects",
        ":build",
        ":node_modules/happy-dom",
        "//projects/jomcgi-site/edge:migration_routes",
    ],
    entry_point = "homelab-built.test.mjs",
)

# The first screen, the table, the marks and the controls of the built homelab
# page, and the page with no script, in Chromium (HOME-2744).
js_test(
    name = "homelab_browser_test",
    size = "medium",
    args = ["dist"],
    chdir = package_name(),
    data = [
        ":build",
        ":preview_shots",
        ":src",
        "//projects/shared/design-system/check",
    ],
    entry_point = "homelab-browser.mjs",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

# The actual published pages, including generated diagrams, under the hosting
# CSP in light/dark and desktop/mobile. Chromium is pinned and runs offline.
js_test(
    name = "browser_test",
    size = "large",
    chdir = package_name(),
    data = [
        "budget.mjs",
        ":build",
        ":node_modules/axe-core",
        ":node_modules/playwright",
        ":src",
    ],
    entry_point = "browser.test.mjs",
)

js_test(
    name = "stars_built_test",
    args = ["$(rootpath :build)"],
    data = [
        "budget.mjs",
        ":build",
        ":node_modules/axe-core",
        ":node_modules/happy-dom",
        "//projects/jomcgi-site/data:stars_summary",
    ],
    entry_point = "stars-built.mjs",
)

js_test(
    name = "stars_browser_test",
    size = "medium",
    args = ["$(rootpath :build)"],
    data = [
        "budget.mjs",
        "src/focal-ramp.generated.css",
        "stars-built.mjs",
        "writable-copy.mjs",
        ":build",
        ":node_modules/@sparticuz/chromium",
        ":node_modules/axe-core",
        ":node_modules/happy-dom",
        ":node_modules/playwright",
        "//projects/jomcgi-site/data:snapshot_inputs",
    ],
    entry_point = "stars-browser.mjs",
)

# The node lists of the home cluster. The test of /homelab compares its count of
# the nodes with them.
copy_file(
    name = "cluster_node_lists",
    src = "//projects/home-cluster/nodes:bootstrap-nodes.sh",
    out = "cluster-node-lists.sh",
)

js_library(
    name = "test_src",
    srcs = glob(["src/**/*.test.tsx"]) + [
        "budget.d.mts",
        "budget.mjs",
        "factory-ages.d.mts",
        "factory-ages.mjs",
        "factory-variants.d.mts",
        "factory-variants.mjs",
        "home-built.mjs",
        "prerendered.d.mts",
        "prerendered.mjs",
        "src/factory/test-fixtures.ts",
        "src/setup.ts",
        "vitest.config.ts",
    ],
    data = [
        ":cluster_node_lists",
        "//:document_paths",
        "//projects:project_directories",
    ],
    deps = [
        ":hub_migration_sources",
        ":node_modules/@testing-library/dom",
        ":node_modules/@testing-library/react",
        ":node_modules/@types/react",
        ":node_modules/@types/react-dom",
        ":node_modules/axe-core",
        ":node_modules/happy-dom",
        ":node_modules/vitest",
        ":src",
        "//projects/factory-storyboard:web_fixtures",
        "//projects/jomcgi-site/check:redirects",
    ],
)

js_test(
    name = "blog_claims_test",
    data = [
        "package.json",
        ":hub_site_inputs",
    ],
    entry_point = "blog-claims.test.mjs",
)

vitest_bin.vitest_test(
    name = "test",
    args = ["run"],
    chdir = package_name(),
    data = [":test_src"],
)

typescript_bin.tsc_test(
    name = "typecheck",
    args = ["--noEmit"],
    chdir = package_name(),
    data = [":test_src"],
    include_transitive_types = True,
)

# Fails when the copy of the site palette differs from the token source.
js_test(
    name = "palette_test",
    data = [
        "src/palette.generated.css",
        "//projects/shared/design-system:site_palette",
    ],
    entry_point = "palette_test.mjs",
)

# Fails when the copy of the ramp of the focal hue differs from the token source.
js_test(
    name = "focal_ramp_test",
    data = [
        "src/focal-ramp.generated.css",
        "//projects/shared/design-system:site_ramp",
    ],
    entry_point = "focal_ramp_test.mjs",
)

# The font files and the font stacks of the site are those of the house kit, and
# each corner is 2px.
js_test(
    name = "fonts_test",
    data = glob(["src/assets/fonts/**"]) + [
        "src/palette.css",
        "//projects/factory/discord/libs:sri_test.py",
        "//projects/shared/design-system:site_fonts",
    ],
    entry_point = "fonts_test.mjs",
    no_copy_to_bin = ["//projects/factory/discord/libs:sri_test.py"],
)

# The times and the curves of the site are those of the house kit.
js_test(
    name = "motion_test",
    data = [
        "src/home-page.tsx",
        "src/palette.css",
        "//projects/shared/design-system/kit:site_motion",
    ],
    entry_point = "motion_test.mjs",
)

js_test(
    name = "trips_built_test",
    args = ["$(rootpath :build)"],
    data = [
        "budget.mjs",
        "writable-copy.mjs",
        ":build",
        "//projects/jomcgi-site/data:trip_snapshot",
    ],
    entry_point = "trips-built.test.mjs",
)
