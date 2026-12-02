load("@rules_shell//shell:sh_test.bzl", "sh_test")

sh_test(
    name = "render_test",
    srcs = ["render_test.sh"],
    args = [
        "$(rootpath @multitool//tools/helm)",
        "$(rootpath @external_secrets_chart_2_15_0//:Chart.yaml)",
        "$(rootpath //projects/home-cluster/platform/external-secrets:values.yaml)",
        "$(rootpath operator-objects.awk)",
        "$(rootpath //projects/home-cluster/platform/external-secrets:resources/upstream/operator.yaml)",
        "$(rootpath crd-objects.awk)",
        "$(rootpath //projects/home-cluster/platform/external-secrets:resources/upstream/crds.yaml)",
    ],
    data = [
        "crd-objects.awk",
        "operator-objects.awk",
        "//projects/home-cluster/platform/external-secrets:resources/upstream/crds.yaml",
        "//projects/home-cluster/platform/external-secrets:resources/upstream/operator.yaml",
        "//projects/home-cluster/platform/external-secrets:values.yaml",
        "@external_secrets_chart_2_15_0//:Chart.yaml",
        "@external_secrets_chart_2_15_0//:chart_files",
        "@multitool//tools/helm",
    ],
)
