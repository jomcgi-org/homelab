# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_binary", "js_test")

js_binary(
    name = "check_mermaid",
    data = [
        "mermaid_lib.mjs",
        "//:node_modules/happy-dom",
        "//:node_modules/markdown-it",
        "//:node_modules/mermaid",
    ],
    entry_point = "check_mermaid.mjs",
)

js_test(
    name = "check_mermaid_test",
    data = [
        "mermaid_lib.mjs",
        "//:node_modules/happy-dom",
        "//:node_modules/markdown-it",
        "//:node_modules/mermaid",
    ],
    entry_point = "check_mermaid.test.mjs",
)
