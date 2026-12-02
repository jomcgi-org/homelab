exports_files(
    [
        "application.yaml",
        "checks/allowed.yaml",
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
