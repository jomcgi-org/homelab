load("//bazel/helm:defs.bzl", "helm_admissibility_render")

exports_files(
    ["application.yaml"],
    visibility = ["//projects/factory/chart:__pkg__"],
)

filegroup(
    name = "deploy_values",
    srcs = ["values.yaml"],
    visibility = [
        # recommender_test finds the requests that the weekly report covers.
        "//projects/capacity-forecast/chart:__pkg__",
        "//projects/factory/chart:__pkg__",
        "//projects/factory/chart/gate:__pkg__",
        "//projects/factory/db:__pkg__",
        "//projects/factory/harness/claude:__pkg__",
        "//projects/factory/harness/codex:__pkg__",
        "//projects/factory/harness/model:__pkg__",
        "//projects/factory/tests/chart_package:__pkg__",
        "//projects/home-cluster/platform/authentik/chart:__pkg__",
        "//projects/home-cluster/platform/network-policy/tests:__pkg__",
        "//projects/home-cluster/platform/otel-collector/chart:__pkg__",
        "//projects/home-cluster/platform/priority:__pkg__",
    ],
)

helm_admissibility_render(
    name = "render_manifests",
    chart = "projects/factory/chart",
    chart_files = "//projects/factory/chart:chart",
    namespace = "factory",
    release_name = "factory",
    values_files = [":deploy_values"],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
