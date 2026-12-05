load("//bazel/helm:defs.bzl", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

helm_chart(
    name = "chart",
    images = {"image": "//projects/grimoire/corpus:image.info"},
    # Strict digest validation needs the build-time image values below.
    lint = False,  # keep
    publish = True,
    visibility = ["//visibility:public"],
)

filegroup(
    name = "image_values",
    srcs = [":chart.images_values"],
    visibility = ["//projects/grimoire/corpus/deploy:__pkg__"],
)

py_test(
    name = "corpus_chart_test",
    srcs = ["corpus_chart_test.py"],
    data = [
        "Chart.yaml",
        "values.yaml",
        "//projects/grimoire/corpus/deploy:application.yaml",
        "//projects/grimoire/data/resources:policy.yaml",
        "//projects/grimoire/data/resources:storage.yaml",
        "//projects/home-cluster/platform/onepassword:admission.yaml",
        "@multitool//tools/helm",
    ] + glob([
        "templates/**",
        "charts/**",
    ]),
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
