load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

sh_test(
    name = "render_test",
    srcs = ["render_test.sh"],
    args = [
        "$(rootpath @multitool//tools/helm)",
        "$(rootpath @cloudnative_pg_chart_0_30_0//file)",
        "$(rootpath //projects/home-cluster/platform/cloudnative-pg/deploy:values.yaml)",
        "$(rootpath //projects/home-cluster/platform/cloudnative-pg:values.yaml)",
        "$(rootpath operator-objects.awk)",
        "$(rootpath //projects/home-cluster/platform/cloudnative-pg/resources/upstream:operator.yaml)",
        "$(rootpath crd-objects.awk)",
        "$(rootpath //projects/home-cluster/platform/cloudnative-pg/resources/upstream:crds.yaml)",
    ],
    data = [
        "crd-objects.awk",
        "operator-objects.awk",
        "//projects/home-cluster/platform/cloudnative-pg:values.yaml",
        "//projects/home-cluster/platform/cloudnative-pg/deploy:values.yaml",
        "//projects/home-cluster/platform/cloudnative-pg/resources/upstream:crds.yaml",
        "//projects/home-cluster/platform/cloudnative-pg/resources/upstream:operator.yaml",
        "@cloudnative_pg_chart_0_30_0//file",
        "@multitool//tools/helm",
    ],
)

py_test(
    name = "backup_support_test",
    srcs = ["backup_support_test.py"],
    data = [
        "//projects/grimoire/data/resources:database.yaml",
        "//projects/home-cluster/platform/authentik/chart:templates/cnpg-cluster.yaml",
        "//projects/home-cluster/platform/cloudnative-pg/resources/upstream:operator.yaml",
        "//projects/home-manager/data/resources:database.yaml",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "operator_render_test",
    srcs = ["operator_render_test.py"],
    data = [
        "//projects/home-cluster/platform/cloudnative-pg/resources:vendored_resources",
        "@multitool//tools/kustomize",
    ],
    env = {"KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
