# gazelle:ignore
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("@bazel_skylib//rules:build_test.bzl", "build_test")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")

platform_transition_filegroup(
    name = "factory_run_amd64_bin",
    srcs = ["//projects/factory/run/cmd/factory-run"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

tar(
    name = "factory_run_tar_amd64",
    srcs = [":factory_run_amd64_bin"],
    mtree = ["./usr/local/bin/factory-run type=file content=$(execpath :factory_run_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000"],
)

apko_image(
    name = "image",
    # amd64 only: see the `arm64` arg in apko_image.bzl.
    arm64 = False,
    config = "apko.yaml",
    contents = "@factory_run_lock//:contents",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/run",
    tars = [
        ":factory_run_tar_amd64",
    ],
)

build_test(
    name = "image_build_test",
    targets = [":image"],
)
