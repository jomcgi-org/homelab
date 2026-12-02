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
