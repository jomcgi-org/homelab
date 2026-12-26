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

# The style of the memory viewer holds a block too.
kit_block_test(
    name = "memory_viewer_style_block_test",
    src = "//projects/factory/discord/hindsightview:static/app.css",
)
