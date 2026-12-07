load("@rules_go//go:def.bzl", "go_test")
load("//bazel/helm:defs.bzl", "argocd_app", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["values-factory.yaml"],
    visibility = ["//projects/home-cluster/platform/argocd:__pkg__"],
)

helm_chart(
    name = "chart",
    lint = False,
    visibility = ["//visibility:public"],
)

argocd_app(
    name = "argocd",
    chart = "projects/home-cluster/platform/argocd/chart",
    chart_files = ":chart",
    namespace = "argocd",
    release_name = "argocd",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "values.yaml",
        "values-factory.yaml",
    ],
)

# Hand-written Helm regression test, as in platform/kargo.
py_test(
    name = "upgrade_test",
    srcs = ["upgrade_test.py"],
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
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

go_test(
    name = "admission_test",
    srcs = ["admission_test.go"],
    data = ["templates/healer-admission.yaml"],
    deps = [
        "@com_github_google_cel_go//cel",
        "@in_gopkg_yaml_v3//:yaml_v3",
    ],
)

go_test(
    name = "chart_test",
    srcs = ["admission_test.go"],
    deps = [
        "@com_github_google_cel_go//cel:go_default_library",
        "@in_gopkg_yaml_v3//:yaml_v3",
    ],
)
