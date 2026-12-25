load("//bazel/helm:defs.bzl", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

helm_chart(
    name = "chart",
    images = {
        "image": "//projects/roam:image.info",
    },
    # Strict digest validation needs the build-time image values below.
    lint = False,  # keep
    publish = True,
    visibility = ["//visibility:public"],
)

filegroup(
    name = "image_values",
    srcs = [":chart.images_values"],
    visibility = ["//projects/roam/deploy:__pkg__"],
)

py_test(
    name = "chart_test",
    srcs = ["chart_test.py"],
    data = [
        "Chart.yaml",
        "values.yaml",
        "//projects/home-assistant/resources:backup.sh",
        "//projects/home-assistant/resources:fake_rclone.sh",
        "//projects/home-cluster/platform/garage/resources:backup_resources",
        "//projects/roam/deploy:application.yaml",
        "@multitool//tools/helm",
    ] + glob([
        "files/**",
        "templates/**",
    ]),
    env = {
        "APPLICATION_YAML": "$(rootpath //projects/roam/deploy:application.yaml)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
