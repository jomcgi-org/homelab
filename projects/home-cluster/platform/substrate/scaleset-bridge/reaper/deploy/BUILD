load("//bazel/helm:defs.bzl", "helm_admissibility_render")

helm_admissibility_render(
    name = "render_manifests",
    chart = "projects/home-cluster/platform/substrate/scaleset-bridge/reaper/chart",
    chart_files = "//projects/home-cluster/platform/substrate/scaleset-bridge/reaper/chart:chart",
    namespace = "ate-system",
    release_name = "bazel-runner-reaper",
    values_files = [
        "//projects/home-cluster/platform/substrate/scaleset-bridge/deploy:values.yaml",
        "//projects/home-cluster/platform/substrate/scaleset-bridge/reaper/chart:image_values",
    ],
)

exports_files(
    ["application.yaml"],
    visibility = ["//projects/home-cluster/platform/substrate/scaleset-bridge/deploy:__pkg__"],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
