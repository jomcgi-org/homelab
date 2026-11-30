load("//bazel/helm:defs.bzl", "argocd_app", "helm_chart")

exports_files(
    ["values-factory.yaml"],
    visibility = ["//projects/home-cluster/platform/onepassword:__pkg__"],
)

helm_chart(
    name = "chart",
    # The vendored upstream subchart is linted by its own repo, not ours.
    lint = False,
    visibility = ["//visibility:public"],
)

argocd_app(
    name = "onepassword",
    chart = "projects/home-cluster/platform/onepassword/chart",
    chart_files = ":chart",
    namespace = "default",
    release_name = "connect",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "values.yaml",
    ],
)
