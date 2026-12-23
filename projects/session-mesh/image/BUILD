# gazelle:ignore

load("@bazel_skylib//rules:build_test.bzl", "build_test")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")
load("//bazel/tools/pytest:defs.bzl", "py_test")

apko_image(
    name = "image",
    arm64 = False,
    config = "apko.yaml",
    contents = "@session_mesh_lock//:contents",
    repository = "ghcr.io/jomcgi/homelab/projects/session-mesh/image",
    tars = ["//projects/session-mesh/control:release_tar"],
    visibility = ["//visibility:public"],
)

build_test(
    name = "image_build_test",
    targets = [":image"],
)

py_test(
    name = "image_config_test",
    size = "small",
    srcs = ["image_config_test.py"],
    data = ["apko.yaml"],
    deps = ["@pip//pyyaml"],
)
