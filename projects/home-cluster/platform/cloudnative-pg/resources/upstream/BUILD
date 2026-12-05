exports_files(
    ["crds.yaml"],
    visibility = ["//projects/home-cluster/platform/cloudnative-pg/tests:__pkg__"],
)

exports_files(
    ["operator.yaml"],
    visibility = [
        "//projects/home-cluster/platform/cloudnative-pg/tests:__pkg__",
        "//projects/home-cluster/platform/image-audit:__pkg__",
    ],
)

filegroup(
    name = "vendored_resources",
    srcs = glob(["*.yaml"]),
    visibility = ["//projects/home-cluster/platform/cloudnative-pg/resources:__pkg__"],
)
