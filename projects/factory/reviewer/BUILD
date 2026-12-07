load("@aspect_rules_js//js:defs.bzl", "js_test")

exports_files(
    ["INVARIANTS.yaml"],
    visibility = ["//projects/factory/preflight:__pkg__"],
)

js_test(
    name = "regression_publish_test",
    data = ["regression-comparison.workflow.yml"],
    entry_point = "regression_publish.test.mjs",
)

exports_files(
    ["merge-authority.md"],
    visibility = ["//projects/factory:__pkg__"],
)
