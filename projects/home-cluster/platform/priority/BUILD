load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "priority_test",
    srcs = ["priority_test.py"],
    # The chart filegroups carry their own *_test.py files; run only this one.
    args = ["$(rootpath priority_test.py)"],
    data = [
        "priority-class.yaml",
        "//projects/factory/db/resources:cluster.yaml",
        "//projects/factory/kagent-postgres/resources:cluster.yaml",
        "//projects/home-cluster/platform/authentik/chart",
        "//projects/home-cluster/platform/edge/chart",
        "//projects/home-cluster/platform/garage/resources:garage.yaml",
        "//projects/home-cluster/platform/onepassword/chart",
        "@multitool//tools/helm",
    ],
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

filegroup(
    name = "factory_render_inputs",
    srcs = ["priority-class.yaml"],
    visibility = ["//projects:__pkg__"],
)

py_test(
    name = "alert_signin_priority_test",
    srcs = ["alert_signin_priority_test.py"],
    args = ["$(rootpath alert_signin_priority_test.py)"],
    data = [
        "//projects:cnpg_resources",
        "//projects/home-cluster/platform/authentik/chart",
        "//projects/home-cluster/platform/onepassword/chart",
        "//projects/home-cluster/platform/prometheus/resources:kustomize_base",
        "//projects/home-cluster/platform/prometheus/resources/alert-relay/chart",
        "@multitool//tools/helm",
        "@multitool//tools/kustomize",
    ],
    env = {
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
