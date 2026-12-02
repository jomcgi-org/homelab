# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_binary", "js_image_layer", "js_test")

js_binary(
    name = "server",
    data = [
        "policy.mjs",
        "server.mjs",
    ],
    entry_point = "main.mjs",
)

js_image_layer(
    name = "layers",
    binary = ":server",
    root = "/app",
    visibility = ["//projects/jomcgi-site:__pkg__"],
)

js_test(
    name = "policy_test",
    data = ["policy.mjs"],
    entry_point = "policy.test.mjs",
)

js_test(
    name = "publish_test",
    data = [
        "policy.mjs",
        "server.mjs",
    ],
    entry_point = "publish.test.mjs",
)
