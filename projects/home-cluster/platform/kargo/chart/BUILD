load("//bazel/helm:defs.bzl", "argocd_app", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

helm_chart(
    name = "chart",
    lint = False,
    visibility = ["//visibility:public"],
)

argocd_app(
    name = "kargo",
    chart = "projects/home-cluster/platform/kargo/chart",
    chart_files = ":chart",
    namespace = "kargo",
    release_name = "kargo",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "values.yaml",
    ],
)

argocd_app(
    name = "kargo-factory",
    chart = "projects/home-cluster/platform/kargo/chart",
    chart_files = ":chart",
    namespace = "kargo",
    release_name = "kargo",
    tags = [
        "helm",
        "template",
    ],
    target_suffix = "_factory",
    values_files = [
        "values.yaml",
        "values-factory.yaml",
    ],
)

# Hand-written test target (this directory has no gazelle-managed Python).
# argocd_app only proves the chart renders; nothing there reads the promotion
# steps. This pins the staged revision gate (#4745): off by default it changes
# nothing in the render, and on it places an http step after argocd-wait on
# a fixture Stage's revisionURL, keyed on chart_version. The data glob materializes
# the chart as runfiles so helm can render it during the test.
py_test(
    name = "promotion_gate_test",
    srcs = ["promotion_gate_test.py"],
    data = [
        "Chart.lock",
        "Chart.yaml",
        "values.yaml",
        "values-factory.yaml",
        "@multitool//tools/helm",
    ] + glob([
        "templates/**/*",
        "charts/**/*",
    ]),
    env = {
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = ["@pip//pyyaml"],
)
