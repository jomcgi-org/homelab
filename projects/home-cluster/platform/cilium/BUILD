load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# The Cilium values, read by substrate/resources/resources_test.py: the egress
# scanner runs under gVisor and reaches the engine gate only while
# socketLB.hostNamespaceOnly stays true (substrate/egress-scan/gate/README.md).
exports_files(
    ["values.yaml"],
    visibility = ["//projects/home-cluster/platform/substrate/resources:__pkg__"],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = [
        "//projects:__pkg__",
        "//projects/home-cluster/platform/priority:__pkg__",
    ],
)

py_test(
    name = "cilium_test",
    srcs = ["cilium_test.py"],
    data = [
        "application.yaml",
        "chart-mirror.json",
        "check-images.sh",
        "images.lock",
        "values.yaml",
        "//bazel/helm:mirror-cilium-images.sh",
        "//projects/home-cluster:bootstrap-gitops.sh",
    ],
    deps = ["@pip//pyyaml"],
)

sh_test(
    name = "chart_upgrade_test",
    srcs = ["chart_upgrade_test.sh"],
    args = [
        "$(rootpath @multitool//tools/helm)",
        "$(rootpath @multitool//tools/yq)",
    ],
    data = [
        "check-images.sh",
        "images-ghcr.yaml",
        "//bazel/helm:mirror-chart.py",
        "//bazel/helm:mirror-cilium-images.sh",
        "@multitool//tools/helm",
        "@multitool//tools/yq",
    ],
)
