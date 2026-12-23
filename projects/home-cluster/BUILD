load("//bazel/tools/pytest:defs.bzl", "py_test")

# The test needs the script, both charts and helm as runfiles.
# gazelle:exclude bootstrap_gitops_test.py

exports_files(
    ["INVARIANTS.yaml"],
    visibility = [
        "//projects:__pkg__",
        "//projects/factory/preflight:__pkg__",
    ],
)

exports_files(
    [
        "factory-root-application.yaml",
        "kustomization.yaml",
        "rehearse-substrate-ca.sh",
        "root/root-application.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

exports_files(
    ["README.md"],
    visibility = ["//projects/home-cluster/platform/prometheus/stack:__pkg__"],
)

exports_files(
    ["bootstrap-gitops.sh"],
    visibility = ["//projects/home-cluster/platform/cilium:__pkg__"],
)

py_test(
    name = "bootstrap_gitops_test",
    srcs = ["bootstrap_gitops_test.py"],
    data = [
        "bootstrap-gitops.sh",
        "factory-root-application.yaml",
        "//projects/home-cluster/platform/argocd/chart",
        "//projects/home-cluster/platform/onepassword/chart",
        "@multitool//tools/helm",
    ],
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
