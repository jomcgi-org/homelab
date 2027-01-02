# Hand-maintained rules_js app.
# gazelle:ignore
# gazelle:exclude src
load("@aspect_rules_js//js:defs.bzl", "js_library", "js_run_binary", "js_test")
load("@bazel_skylib//rules:build_test.bzl", "build_test")
load("@npm//:defs.bzl", "npm_link_all_packages")
load("@npm//projects/home-manager/web:typescript/package_json.bzl", typescript_bin = "bin")
load("@npm//projects/home-manager/web:vite/package_json.bzl", vite_bin = "bin")
load("@npm//projects/home-manager/web:vitest/package_json.bzl", vitest_bin = "bin")

npm_link_all_packages(name = "node_modules")

js_library(
    name = "src",
    srcs = glob(
        ["src/**"],
        exclude = ["src/tests/**"],
    ) + [
        "index.html",
        "package.json",
        "tsconfig.json",
        "vite.config.ts",
    ],
    deps = [
        ":node_modules/react",
        ":node_modules/react-dom",
        ":node_modules/vite",
    ],
)

vite_bin.vite_binary(name = "vite")

js_run_binary(
    name = "build",
    srcs = [":src"],
    args = ["build"],
    chdir = package_name(),
    out_dirs = ["dist"],
    tool = ":vite",
    visibility = ["//projects/home-manager:__subpackages__"],
)

build_test(
    name = "build_test",
    targets = [":build"],
)

js_library(
    name = "test_src",
    srcs = glob(["src/tests/**"]) + ["vitest.config.ts"],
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

# Fails when the copy of the Survey roles differs from the token source.
js_test(
    name = "palette_test",
    data = [
        "src/roles.generated.css",
        "//projects/shared/design-system:roles_css",
    ],
    entry_point = "palette_test.mjs",
)
