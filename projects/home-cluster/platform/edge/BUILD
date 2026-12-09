exports_files(
    ["application.yaml"],
    visibility = [
        "//projects:__pkg__",
        # The Grimoire lane test checks the client secret is ignored.
        "//projects/grimoire/campaign/chart:__pkg__",
        "//projects/home-cluster/platform/edge/chart:__pkg__",
        "//projects/home-cluster/platform/image-audit:__pkg__",
    ],
)

exports_files(
    ["kustomization.yaml"],
    visibility = ["//projects:__pkg__"],
)
