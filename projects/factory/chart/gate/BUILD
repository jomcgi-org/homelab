load("//bazel/tools/pytest:defs.bzl", "py_test")

# REVIEW.md "Joe decides" gates this package: gate_config.json pins the gate
# config the chart renders from the deploy values (HOME-1769). It renders both
# values files while the Application still reads the Git overlay (HOME-1575).
py_test(
    name = "gate_config_test",
    srcs = ["gate_config_test.py"],
    # The chart sources carry the chart's own tests; collect only this file.
    args = ["$(rootpath gate_config_test.py)"],
    data = [
        "gate_config.json",
        "//projects/factory/chart",
        "//projects/factory/chart:Chart.yaml",
        "//projects/factory/chart:values-homelab.yaml",
        "//projects/factory/deploy:deploy_values",
        "@multitool//tools/helm",
    ],
    env = {
        "BUNDLED_VALUES": "$(rootpath //projects/factory/chart:values-homelab.yaml)",
        "FACTORY_CHART": "$(rootpath //projects/factory/chart:Chart.yaml)",
        "GATE_CONFIG": "$(rootpath gate_config.json)",
        "GIT_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = ["@pip//pyyaml"],
)
