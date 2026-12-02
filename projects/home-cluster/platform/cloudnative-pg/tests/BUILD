load("@rules_shell//shell:sh_test.bzl", "sh_test")

sh_test(
    name = "render_test",
    srcs = ["render_test.sh"],
    args = [
        "$(rootpath @multitool//tools/helm)",
        "$(rootpath @cloudnative_pg_chart_0_29_0//file)",
        "$(rootpath //projects:home-cluster/platform/cloudnative-pg/deploy/values.yaml)",
        "$(rootpath //projects:home-cluster/platform/cloudnative-pg/values.yaml)",
        "$(rootpath operator-objects.awk)",
        "$(rootpath //projects:home-cluster/platform/cloudnative-pg/resources/upstream/operator.yaml)",
        "$(rootpath crd-objects.awk)",
        "$(rootpath //projects:home-cluster/platform/cloudnative-pg/resources/upstream/crds.yaml)",
    ],
    data = [
        "crd-objects.awk",
        "operator-objects.awk",
        "//projects:home-cluster/platform/cloudnative-pg/deploy/values.yaml",
        "//projects:home-cluster/platform/cloudnative-pg/resources/upstream/crds.yaml",
        "//projects:home-cluster/platform/cloudnative-pg/resources/upstream/operator.yaml",
        "//projects:home-cluster/platform/cloudnative-pg/values.yaml",
        "@cloudnative_pg_chart_0_29_0//file",
        "@multitool//tools/helm",
    ],
)
