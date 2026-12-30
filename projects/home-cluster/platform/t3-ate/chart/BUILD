load("//bazel/helm:defs.bzl", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:exclude chart_test.py

helm_chart(
    name = "chart",
    images = {
        "image": "//projects/home-cluster/platform/t3-ate/image:image.info",
    },
    lint = True,
    publish = True,
    visibility = ["//visibility:public"],
)

filegroup(
    name = "image_values",
    srcs = [":chart.images_values"],
    visibility = ["//projects/home-cluster/platform/t3-ate/deploy:__pkg__"],
)

py_test(
    name = "chart_test",
    srcs = ["chart_test.py"],
    data = [
        "Chart.yaml",
        "values.yaml",
        "//projects/home-cluster/platform/onepassword:admission.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:coder-v2-pool.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:planner-v2-pool.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:reviewer-v2-systrap-pool.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork/factory-v2-provision:kustomize_inputs",
        "//projects/home-cluster/platform/t3-ate/deploy:deploy_values",
        "@multitool//tools/helm",
    ] + glob(["templates/**/*"]),
    env = {
        "DEPLOY_VALUES": "$(rootpath //projects/home-cluster/platform/t3-ate/deploy:deploy_values)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "ONEPASSWORD_ADMISSION": "$(rootpath //projects/home-cluster/platform/onepassword:admission.yaml)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
