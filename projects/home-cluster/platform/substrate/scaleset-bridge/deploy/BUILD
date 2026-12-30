load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:exclude deploy_test.py
# gazelle:exclude onepassword
# gazelle:exclude remote-forward
# gazelle:exclude trigger

exports_files(
    ["values.yaml"],
    visibility = ["//projects/home-cluster/platform/substrate/scaleset-bridge/reaper/deploy:__pkg__"],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "factory-remote-application.yaml",
        "kustomization.yaml",
        "remote-application.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

py_test(
    name = "deploy_test",
    srcs = ["deploy_test.py"],
    data = [
        "application.yaml",
        "factory-remote-application.yaml",
        "factory-remote-values.yaml",
        "kustomization.yaml",
        "onepassword/Chart.yaml",
        "onepassword/templates/onepassword.yaml",
        "onepassword/values.yaml",
        "remote-application.yaml",
        "remote-forward/forward.py",
        "remote-forward/kustomization.yaml",
        "remote-forward/session-forward.yaml",
        "remote-values.yaml",
        "trigger/kustomization.yaml",
        "trigger/trigger.py",
        "trigger/trigger.yaml",
        "values.yaml",
        "//projects/home-cluster/platform/onepassword:admission.yaml",
        "//projects/home-cluster/platform/substrate/scaleset-bridge/reaper/chart",
        "//projects/home-cluster/platform/substrate/scaleset-bridge/reaper/deploy:application.yaml",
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
