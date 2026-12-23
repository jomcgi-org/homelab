load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:exclude deploy_test.py
# gazelle:exclude onepassword
# gazelle:exclude trigger

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

py_test(
    name = "deploy_test",
    srcs = ["deploy_test.py"],
    data = [
        "application.yaml",
        "onepassword/Chart.yaml",
        "onepassword/templates/onepassword.yaml",
        "onepassword/values.yaml",
        "trigger/kustomization.yaml",
        "trigger/trigger.py",
        "trigger/trigger.yaml",
        "values.yaml",
        "//projects/home-cluster/platform/onepassword:admission.yaml",
        "@multitool//tools/helm",
        "@multitool//tools/kustomize",
    ],
    env = {
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
        "ONEPASSWORD_ADMISSION": "$(rootpath //projects/home-cluster/platform/onepassword:admission.yaml)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
