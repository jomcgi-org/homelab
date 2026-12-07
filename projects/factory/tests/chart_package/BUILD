load("//bazel/helm:push.bzl", "helm_package")

helm_package(
    name = "test_package",
    testonly = True,
    srcs = ["//projects/factory/chart"],
    homelab_values = "//projects/factory/deploy:deploy_values",
    values_overlay = "images.yaml",
    visibility = ["//projects/factory/chart:__pkg__"],
)
