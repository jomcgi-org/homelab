load("//bazel/tools/pytest:defs.bzl", "py_test")

# The preflight runs directly from a checkout. Exercise that same script in runfiles.
# gazelle:exclude dns_preflight.py

py_test(
    name = "dns_preflight_test",
    srcs = ["dns_preflight_test.py"],
    data = [
        "dns_preflight.py",
        "resources/baseline.yaml",
    ],
    deps = ["@pip//pyyaml"],
)

exports_files(
    ["resources/argocd.yaml"],
    visibility = [
        "//projects/home-cluster/platform/external-secrets/chart:__pkg__",
        "//projects/home-cluster/platform/network-policy/tests:__pkg__",
    ],
)

exports_files(
    [
        "resources/kube-system.yaml",
        "resources/onepassword.yaml",
    ],
    visibility = ["//projects/home-cluster/platform/network-policy/tests:__pkg__"],
)

exports_files(
    ["dns_preflight.py"],
    visibility = ["//projects/shared/helm/factory-library:__pkg__"],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
