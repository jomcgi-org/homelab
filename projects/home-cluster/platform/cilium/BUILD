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
    visibility = ["//projects:__pkg__"],
)

py_test(
    name = "cilium_test",
    srcs = ["cilium_test.py"],
    data = [
        "application.yaml",
        "chart-mirror.json",
        "//projects/home-cluster:bootstrap-gitops.sh",
        "check-images.sh",
        "images.lock",
        "//bazel/helm:mirror-cilium-images.sh",
    ],
    deps = ["@pip//pyyaml"],
)
