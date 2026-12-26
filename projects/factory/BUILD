load("//projects/shared/design-system/kit:blocks.bzl", "kit_block_test")

exports_files(
    ["INVARIANTS.yaml"],
    visibility = [
        "//projects:__pkg__",
        "//projects/factory/preflight:__pkg__",
    ],
)

exports_files(
    [
        "buckets/application.yaml",
        "buckets/kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

exports_files(
    ["ARCHITECTURE.md"],
    visibility = ["//projects/home-cluster/platform/garage/resources:__pkg__"],
)

# The style of the broker login page holds a block of the house kit. This test
# fails when the block differs from the sources of the kit.
kit_block_test(
    name = "broker_login_style_block_test",
    src = "//projects/factory/broker/grant:login.css",
)

# The memory viewer holds a style block with its marks, and the scripts of the kit.
kit_block_test(
    name = "memory_viewer_script_block_test",
    src = "//projects/factory/discord/hindsightview:static/kit.js",
)

kit_block_test(
    name = "memory_viewer_style_block_test",
    src = "//projects/factory/discord/hindsightview:static/app.css",
    marks = [
        "//projects/factory/discord/hindsightview:static/mark-blocked.svg",
        "//projects/factory/discord/hindsightview:static/mark-chevron.svg",
        "//projects/factory/discord/hindsightview:static/mark-failed.svg",
        "//projects/factory/discord/hindsightview:static/mark-merged.svg",
        "//projects/factory/discord/hindsightview:static/mark-merging.svg",
        "//projects/factory/discord/hindsightview:static/mark-queued.svg",
        "//projects/factory/discord/hindsightview:static/mark-review.svg",
        "//projects/factory/discord/hindsightview:static/mark-running.svg",
        "//projects/factory/discord/hindsightview:static/mark-shipped.svg",
        "//projects/factory/discord/hindsightview:static/mark-stopped.svg",
    ],
)
