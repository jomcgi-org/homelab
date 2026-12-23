exports_files(
    [
        "application.yaml",
        "checks/denied.yaml",
        "resources/kustomization.yaml",
        "resources/upstream/crds.yaml",
        "resources/upstream/operator.yaml",
        "values.yaml",
    ],
    visibility = ["//projects/home-cluster/platform/external-secrets:__subpackages__"],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

exports_files(
    ["checks/allowed.yaml"],
    visibility = [
        "//projects/factory/chart:__pkg__",
        "//projects/home-cluster/platform/external-secrets:__subpackages__",
    ],
)

filegroup(
    name = "vendored_resources",
    srcs = glob(["resources/**/*.yaml"]),
    visibility = [
        "//projects:__pkg__",
        "//projects/home-cluster/platform/image-audit:__pkg__",
    ],
)
