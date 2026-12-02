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
        "resources/cilium.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

sh_test(
    name = "render_test",
    srcs = ["render_test.sh"],
    args = [
        "$(rootpath @multitool//tools/helm)",
        "$(rootpath @cilium_chart_1_20_4//file)",
        "$(rootpath render.sh)",
        "$(rootpath resources/cilium.yaml)",
    ],
    data = [
        "render.sh",
        "resources/cilium.yaml",
        "values.yaml",
        "@cilium_chart_1_20_4//file",
        "@multitool//tools/helm",
    ],
)

py_test(
    name = "inventory_test",
    srcs = ["inventory_test.py"],
    data = [
        "application.yaml",
        "previous-render.json",
    ] + glob(["resources/*.yaml"]),
    deps = ["@pip//pyyaml"],
)
