exports_files(
    [
        "resources/grant.yaml",
        "resources/rate-limit-patch.yaml",
    ],
    visibility = ["//projects/scotland-connector/chart:__pkg__"],
)

exports_files(
    ["resources/route.yaml"],
    visibility = [
        "//projects/home-cluster/platform/edge-admission/admission:__pkg__",
        "//projects/scotland-connector/chart:__pkg__",
    ],
)

exports_files(
    ["values.yaml"],
    visibility = [
        "//projects/scotland-connector/chart:__pkg__",
        "//projects/scotland-connector/deploy:__pkg__",
    ],
)
