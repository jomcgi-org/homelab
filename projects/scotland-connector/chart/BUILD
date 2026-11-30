load("//bazel/helm:defs.bzl", "argocd_app", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

helm_chart(
    name = "chart",
    images = {
        "image": "//projects/scotland-connector/image:image.info",
    },
    lint = False,
    publish = True,
    visibility = [
        "//projects/scotland-connector:__subpackages__",  # keep
        "//visibility:public",
    ],
)

filegroup(
    name = "image_values",
    srcs = [":chart.images_values"],
    visibility = ["//projects/scotland-connector/deploy:__pkg__"],
)

# Kept here, not generated from deploy/application.yaml, because gazelle
# resets chart visibility otherwise.
argocd_app(
    name = "scotland-connector",
    chart = "projects/scotland-connector/chart",
    chart_files = ":chart",
    generate_manifests = False,
    namespace = "scotland-connector",
    release_name = "scotland-connector",
    tags = [
        "helm",
        "template",
    ],
    values_files = ["//projects/scotland-connector/deploy:deploy_values"],
)

py_test(
    name = "chart_posture_test",
    srcs = ["chart_posture_test.py"],
    data = [
        "Chart.yaml",
        "values.yaml",
        "//projects/home-cluster/platform/edge-tunnel/resources:route.yaml",
        "//projects/scotland-connector/deploy:deploy_values",
        "//projects/scotland-connector/factory:resources/route.yaml",
        "//projects/scotland-connector/factory:values.yaml",
        "@multitool//tools/helm",
    ] + glob(["templates/**/*"]),
    env = {
        "DEPLOY_VALUES": "$(rootpath //projects/scotland-connector/deploy:deploy_values)",
        "FACTORY_VALUES": "$(rootpath //projects/scotland-connector/factory:values.yaml)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "rate_limit_acceptance_test",
    srcs = ["rate_limit_acceptance_test.py"],
    # The edge chart filegroup carries edge_test.py; run only this file.
    args = ["$(rootpath rate_limit_acceptance_test.py)"],
    data = [
        "Chart.yaml",
        "values.yaml",
        "//projects/home-cluster/platform/edge/chart",
        "//projects/scotland-connector/deploy:deploy_values",
        "//projects/scotland-connector/factory:resources/grant.yaml",
        "//projects/scotland-connector/factory:resources/rate-limit-patch.yaml",
        "//projects/scotland-connector/factory:resources/route.yaml",
        "//projects/scotland-connector/internal/meter:meter_source",
        "@envoy_gateway_egctl//:binary",
        "@envoy_proxy_test_bin//:binary",
        "@multitool//tools/helm",
    ] + glob(["templates/**/*"]),
    env = {
        "DEPLOY_VALUES": "$(rootpath //projects/scotland-connector/deploy:deploy_values)",
        "EGCTL_BIN": "$(rootpath @envoy_gateway_egctl//:binary)",
        "ENVOY_BIN": "$(rootpath @envoy_proxy_test_bin//:binary)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
