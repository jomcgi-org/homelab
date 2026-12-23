load("//bazel/helm:defs.bzl", "argocd_app", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["values-factory.yaml"],
    visibility = ["//projects/home-cluster/platform/otel-collector:__pkg__"],
)

helm_chart(
    name = "chart",
    lint = False,
    visibility = ["//visibility:public"],
)

argocd_app(
    name = "otel-collector",
    chart = "projects/home-cluster/platform/otel-collector/chart",
    chart_files = ":chart",
    namespace = "otel-collector",
    release_name = "otel-collector",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "values.yaml",
        "values-factory.yaml",
    ],
)

# Hand-written test target (this directory has no gazelle-managed Python).
# argocd_app only proves the chart renders; nothing there parses the embedded
# collector config. This pins the invariant the chart exists to enforce: with
# an empty allowlist there is no otlp receiver, no traces pipeline, and no OTLP
# port, and the metrics pipeline never accepts arbitrary OTLP. The data glob
# materializes the chart as runfiles so helm can render it during the test.
# The worker log boundary test renders the factory chart package. The chart
# sources are not data here: pytest would collect the factory chart's tests.
py_test(
    name = "collector_optin_test",
    srcs = ["collector_optin_test.py"],
    args = ["$(rootpath collector_optin_test.py)"],
    data = [
        "Chart.yaml",
        "values.yaml",
        "values-factory.yaml",
        "//projects/factory/chart:collector_test_chart",
        "//projects/factory/deploy:deploy_values",
        "//projects/home-cluster/platform/substrate/gvisor-fork:bazel-rbe-pool.yaml",
        "@multitool//tools/helm",
        "@multitool//tools/otelcol-contrib",
    ] + glob(["templates/**/*"]),
    env = {
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "FACTORY_CHART": "$(rootpath //projects/factory/chart:collector_test_chart)",
        "FACTORY_CHART_FIXTURE": "1",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "OTELCOL_BIN": "$(rootpath @multitool//tools/otelcol-contrib)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# Exercises the worker-log boundary against the real factory :chart.package
# archive. Tagged manual so PR affected-targets queries stay decoupled from
# factory image builds; executed in merge-queue and pre-publish main CI.
py_test(
    name = "release_collector_optin_test",
    srcs = ["collector_optin_test.py"],
    args = ["$(rootpath collector_optin_test.py)"],
    data = [
        "Chart.yaml",
        "values.yaml",
        "values-factory.yaml",
        "//projects/factory/chart:collector_release_chart",
        "//projects/factory/deploy:deploy_values",
        "//projects/home-cluster/platform/substrate/gvisor-fork:bazel-rbe-pool.yaml",
        "@multitool//tools/helm",
        "@multitool//tools/otelcol-contrib",
    ] + glob(["templates/**/*"]),
    env = {
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "FACTORY_CHART": "$(rootpath //projects/factory/chart:collector_release_chart)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "OTELCOL_BIN": "$(rootpath @multitool//tools/otelcol-contrib)",
    },
    tags = ["manual"],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
