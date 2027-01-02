# Hand-maintained rules_js app.
# gazelle:ignore
# gazelle:exclude src
load("@aspect_rules_js//js:defs.bzl", "js_library", "js_run_binary", "js_test")
load("@bazel_skylib//rules:build_test.bzl", "build_test")
load("@bazel_skylib//rules:copy_file.bzl", "copy_file")
load("@npm//:defs.bzl", "npm_link_all_packages")
load("@npm//projects/clinical-calc/web:typescript/package_json.bzl", typescript_bin = "bin")
load("@npm//projects/clinical-calc/web:vite/package_json.bzl", vite_bin = "bin")
load("@npm//projects/clinical-calc/web:vitest/package_json.bzl", vitest_bin = "bin")

npm_link_all_packages(name = "node_modules")

SITE_FONTS = "//projects/jomcgi-site/web:src/assets/fonts/"

# The files that other packages make: the page path, and its source. None is in
# git. dev-inputs.mjs copies them into this folder for a local Vite server.
INPUTS = {
    "public/licences/JetBrainsMono.txt": SITE_FONTS + "JetBrainsMono-LICENSE.txt",
    "public/licences/SourceSans3.txt": SITE_FONTS + "SourceSans3-LICENSE.txt",
    "public/licences/SourceSerif4.txt": SITE_FONTS + "SourceSerif4-LICENSE.txt",
    "src/generated/clinical_calc.wasm": "//projects/clinical-calc/rust:clinical_calc.wasm",
    "src/generated/jetbrains-mono.woff2": SITE_FONTS + "jetbrains-mono-5.3.1-latin-wght-normal.woff2",
    "src/generated/roles.css": "//projects/shared/design-system:tokens/survey/roles.css",
    "src/generated/source-sans-3.woff2": SITE_FONTS + "source-sans-3-5.3.2-latin-wght-normal.woff2",
    "src/generated/source-serif-4.woff2": SITE_FONTS + "source-serif-4-5.3.2-latin-opsz-normal.woff2",
    "src/generated/verification-bundle.json": "//projects/clinical-calc/rust:verification-bundle.json",
}

[
    copy_file(
        name = "copy_" + out.replace("/", "_"),
        src = src,
        out = out,
    )
    for out, src in INPUTS.items()
]

js_library(
    name = "inputs",
    srcs = INPUTS.keys(),
)

js_library(
    name = "src",
    srcs = glob(
        [
            "public/**",
            "src/**",
        ],
        exclude = INPUTS.keys() + ["src/__tests__/**"],
    ) + [
        "404.html",
        "docs/api/index.html",
        "docs/index.html",
        "index.html",
        "package.json",
        "tsconfig.json",
        "vite.config.ts",
    ],
    deps = [
        ":inputs",
        ":node_modules/react",
        ":node_modules/react-dom",
        ":node_modules/vite",
    ],
)

vite_bin.vite_binary(name = "vite")

# The static site: dist/ has every file that a host must serve.
js_run_binary(
    name = "build",
    srcs = [":src"],
    args = ["build"],
    chdir = package_name(),
    out_dirs = ["dist"],
    tool = ":vite",
    visibility = ["//projects/clinical-calc:__subpackages__"],
)

build_test(
    name = "build_test",
    targets = [":build"],
)

js_library(
    name = "test_src",
    srcs = glob(["src/__tests__/**"]) + ["vitest.config.ts"],
    deps = [
        ":node_modules/@testing-library/dom",
        ":node_modules/@testing-library/react",
        ":node_modules/@types/react",
        ":node_modules/@types/react-dom",
        ":node_modules/happy-dom",
        ":node_modules/vitest",
        ":src",
    ],
)

# The bridge and the whole page, on the real clinical_calc.wasm and bundle.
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

# The built site in Chromium, with the policy of public/_headers: each view, the
# calculation, axe with real colours, and the page check of the design system.
js_test(
    name = "browser_test",
    size = "medium",
    # Eight screen sizes take about 3 minutes on a free executor.
    timeout = "long",
    args = ["$(rootpath :build)"],
    data = [
        ":build",
        ":inputs",
        ":node_modules/@sparticuz/chromium",
        ":node_modules/axe-core",
        ":node_modules/playwright",
        ":node_modules/vite",
        "//projects/shared/design-system/check",
    ],
    entry_point = "browser-test.mjs",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)
