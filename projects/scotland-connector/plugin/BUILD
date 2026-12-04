load("@aspect_rules_js//js:defs.bzl", "js_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

js_library(
    name = "scotland_trips_skill",
    srcs = ["skills/scotland-trips/SKILL.md"],
    visibility = ["//projects/jomcgi-site/web:__pkg__"],
)

# The Claude Code and OpenAI plugin for the connector. It stays in this
# repository; see the Listings section of ../ARCHITECTURE.md (#7255).
py_test(
    name = "plugin_test",
    srcs = ["plugin_test.py"],
    data = [
        ".claude-plugin/plugin.json",
        ".mcp.json",
        "LICENSE",
        "assets/icon.png",
        "assets/icon-dark.png",
        "mcp.json",
        "plugin.json",
        "skills/scotland-trips/SKILL.md",
    ],
)
