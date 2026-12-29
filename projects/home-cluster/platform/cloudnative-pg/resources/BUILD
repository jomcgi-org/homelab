exports_files(
    ["network-policy.yaml"],
    visibility = ["//projects/home-cluster/platform/network-policy/tests:__pkg__"],
)

filegroup(
    name = "vendored_resources",
    srcs = glob(["*.yaml"]) + ["//projects/home-cluster/platform/cloudnative-pg/resources/upstream:vendored_resources"],
    visibility = [
        "//projects:__pkg__",
        "//projects/home-cluster/platform/cloudnative-pg/tests:__pkg__",
        "//projects/home-cluster/platform/image-audit:__pkg__",
    ],
)
