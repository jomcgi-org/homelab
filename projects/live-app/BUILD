# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_binary", "js_image_layer", "js_library", "js_test")
load("@bazel_skylib//rules:build_test.bzl", "build_test")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")
load("//bazel/tools/pytest:defs.bzl", "py_test")

js_library(
    name = "runtime",
    srcs = ["server.mjs"] + glob(["starter/**"]),
    data = ["//projects/shared/design-system/kit"],
)

# The server needs node:sqlite and import.meta.main of Node 26.
js_binary(
    name = "server",
    data = [
        ":runtime",
        "//projects/shared/design-system/kit",
    ],
    entry_point = "server.mjs",
    node_toolchain = "@nodejs26_linux_amd64//:toolchain",
    patch_node_fs = False,
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

# Runs the server against real folders, git, SQLite and local mock upstreams.
js_test(
    name = "server_test",
    data = [
        ":runtime",
        "//projects/shared/design-system/kit",
    ],
    entry_point = "server.test.mjs",
    node_toolchain = "@nodejs26_linux_amd64//:toolchain",
    patch_node_fs = False,
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

js_image_layer(
    name = "server_layer",
    binary = ":server",
    root = "/app",
)

py_test(
    name = "image_layer_test",
    srcs = ["image_layer_test.py"],
    data = [
        "apko.yaml",
        ":server_layer",
    ],
    env = {"LAYERS": "$(rootpaths :server_layer)"},
    deps = ["@pip//pyyaml"],
)

apko_image(
    name = "image",
    arm64 = False,
    config = "apko.yaml",
    contents = "@live_app_lock//:contents",
    tars = [
        ":server_layer",
    ],
)

build_test(
    name = "image_build_test",
    targets = [":image"],
)
