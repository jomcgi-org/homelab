load("//bazel/helm:defs.bzl", "argocd_app")

argocd_app(
    name = "ate-ci-runner-docs",
    chart = "projects/ate-ci-runner-docs/chart",
    chart_files = "//projects/ate-ci-runner-docs/chart:chart",
    content_rules = True,  # keep
    # The source chart intentionally refuses to render without a built image.
    # argocd_app's manual source-path renderer cannot resolve generated values.
    generate_manifests = False,  # keep
    namespace = "ate-ci-runner-docs",
    release_name = "ate-ci-runner-docs",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/ate-ci-runner-docs/chart:values.yaml",
        "//projects/ate-ci-runner-docs/chart:image_values",
    ],  # keep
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
    ["application.yaml"],
    visibility = [
        "//projects/home-cluster/platform/network-policy:__pkg__",
    ],
)
