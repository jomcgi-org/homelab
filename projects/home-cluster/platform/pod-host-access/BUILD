load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "host_access_test",
    srcs = ["host_access_test.py"],
    data = [
        "resources/kustomization.yaml",
        "resources/policies.yaml",
        "@multitool//tools/kustomize",
    ],
    env = {"KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)"},
    deps = ["@pip//pyyaml"],
)

py_test(
    name = "admission_validations_test",
    srcs = ["admission_validations_test.py"],
    data = ["resources/policies.yaml"],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)
