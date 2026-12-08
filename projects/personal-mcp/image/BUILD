# gazelle:ignore
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("@bazel_skylib//rules:build_test.bzl", "build_test")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")

platform_transition_filegroup(
    name = "personal_mcp_amd64_bin",
    srcs = ["//projects/personal-mcp/cmd/personal-mcp"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

tar(
    name = "personal_mcp_tar_amd64",
    srcs = [":personal_mcp_amd64_bin"],
    mtree = ["./usr/local/bin/personal-mcp type=file content=$(execpath :personal_mcp_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000"],
)

# Same package set as scotland-connector (ca-certificates-bundle, busybox),
# so the lock is seeded from it with config.name and config.checksum updated.
apko_image(
    name = "image",
    # amd64 only: see the `arm64` arg in apko_image.bzl.
    arm64 = False,
    config = "apko.yaml",
    contents = "@personal_mcp_lock//:contents",
    repository = "ghcr.io/jomcgi/homelab/projects/personal-mcp",
    tars = [
        ":personal_mcp_tar_amd64",
    ],
)

build_test(
    name = "image_build_test",
    targets = [":image"],
)
