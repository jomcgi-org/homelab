load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/helm:defs.bzl", "argocd_app")
load("//bazel/tools/pytest:defs.bzl", "py_test")

argocd_app(
    name = "onepassword",
    chart = "projects/home-cluster/platform/onepassword/chart",
    chart_files = "//projects/home-cluster/platform/onepassword/chart:chart",
    namespace = "onepassword",
    release_name = "connect",
    tags = [
        "helm",
        "template",
    ],
    values_files = [
        "//projects/home-cluster/platform/onepassword/chart:values.yaml",
        "//projects/home-cluster/platform/onepassword/chart:values-factory.yaml",
    ],
)

exports_files(
    ["application.yaml"],
    visibility = ["//projects/home-cluster/platform/image-audit:__pkg__"],
)

# The Grimoire and healer chart tests check their 1Password items against
# the allow list.
exports_files(
    ["admission.yaml"],
    visibility = [
        "//projects/grimoire/campaign/chart:__pkg__",
        "//projects/grimoire/corpus/chart:__pkg__",
        "//projects/home-cluster/platform/argocd/healer/chart:__pkg__",
        "//projects/home-cluster/platform/backup-mirror/chart:__pkg__",
        "//projects/home-cluster/platform/substrate/scaleset-bridge/deploy:__pkg__",
        "//projects/home-cluster/platform/t3-ate/chart:__pkg__",
    ],
)

# Requires kubectl and the synced factory cluster.
sh_test(
    name = "admission_test",
    srcs = ["test-admission.sh"],
    data = [
        "//projects/capacity-forecast/chart:templates/worker.yaml",
    ],
    tags = [
        "local",
        "manual",
    ],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "admission.yaml",
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

py_test(
    name = "namespace_items_test",
    srcs = ["namespace_items_test.py"],
    data = [
        "admission.yaml",
        "kustomization.yaml",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
