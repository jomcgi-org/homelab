# gazelle:ignore

load("@rules_shell//shell:sh_test.bzl", "sh_test")

sh_test(
    name = "chart_test",
    size = "small",
    srcs = ["chart_test.sh"],
    data = glob([
        ".helmignore",
        "Chart.yaml",
        "templates/*",
        "values.yaml",
    ]) + ["@multitool//tools/helm"],
    env = {
        "CHART_YAML": "$(rootpath :Chart.yaml)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
)
