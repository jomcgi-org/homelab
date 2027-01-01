load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:exclude deploy_test.py
# gazelle:exclude onepassword

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "attest-remote-application.yaml",
        "factory-remote-application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

py_test(
    name = "deploy_test",
    srcs = ["deploy_test.py"],
    data = [
        "application.yaml",
        "attest-remote-application.yaml",
        "attest-remote-values.yaml",
        "factory-remote-application.yaml",
        "factory-remote-values.yaml",
        "kustomization.yaml",
        "onepassword/Chart.yaml",
        "onepassword/templates/onepassword.yaml",
        "onepassword/values.yaml",
        "remote-values.yaml",
        "values.yaml",
        "//projects/home-cluster/platform/onepassword:admission.yaml",
        "@multitool//tools/helm",
    ],
    env = {
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "ONEPASSWORD_ADMISSION": "$(rootpath //projects/home-cluster/platform/onepassword:admission.yaml)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

filegroup(
    name = "priority_manifests",
    srcs = glob(["*values.yaml"]),
    visibility = ["//projects/home-cluster/platform/priority:__pkg__"],
)
