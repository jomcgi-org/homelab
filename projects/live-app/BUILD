# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_binary", "js_library", "js_test")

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
