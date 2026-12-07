exports_files(
    [
        "crds.yaml",
        "operator.yaml",
    ],
    visibility = ["//projects/home-cluster/platform/cloudnative-pg/tests:__pkg__"],
)

filegroup(
    name = "vendored_resources",
    srcs = glob(["*.yaml"]),
    visibility = ["//projects/home-cluster/platform/cloudnative-pg/resources:__pkg__"],
)
