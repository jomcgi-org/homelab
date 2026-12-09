# gazelle:ignore
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")

platform_transition_filegroup(
    name = "bridge_amd64_bin",
    srcs = ["//projects/home-cluster/platform/t3-ate/cmd/t3-ate-bridge"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

tar(
    name = "bridge_tar_amd64",
    srcs = [":bridge_amd64_bin"],
    mtree = ["./usr/local/bin/t3-ate-bridge type=file content=$(execpath :bridge_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000"],
)

# Same package set as scotland-connector (CA bundle + busybox), so the lock
# is seeded from it with config.name and config.checksum recomputed.
apko_image(
    name = "image",
    # amd64 only: see the `arm64` arg in apko_image.bzl.
    arm64 = False,
    config = "apko.yaml",
    contents = "@t3_ate_lock//:contents",
    repository = "ghcr.io/jomcgi/homelab/projects/home-cluster/platform/t3-ate",
    tars = [":bridge_tar_amd64"],
)
