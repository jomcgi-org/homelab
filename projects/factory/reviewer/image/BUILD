# gazelle:ignore
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("@aspect_rules_py//py:defs.bzl", "py_binary")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")

platform_transition_filegroup(
    name = "reviewer_amd64_bin",
    srcs = ["//projects/factory/reviewer/cmd/reviewer"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

tar(
    name = "reviewer_tar_amd64",
    srcs = [":reviewer_amd64_bin"],
    mtree = ["./usr/local/bin/reviewer type=file content=$(execpath :reviewer_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000"],
)

py_binary(
    name = "history_archive",
    srcs = ["history_archive.py"],
    deps = ["@pip//pyyaml"],
)

genrule(
    name = "history_zip",
    srcs = ["//projects/factory/reviewer:row_history.py"],
    outs = ["row-history.pyz"],
    cmd = "$(location :history_archive) $< $@",
    tools = [":history_archive"],
)

tar(
    name = "history_tar",
    srcs = [":history_zip"],
    mtree = ["./usr/local/lib/row-history.pyz type=file content=$(execpath :history_zip) mode=0444 uid=0 gid=0 time=1672560000"],
)

apko_image(
    name = "image",
    # amd64 only: see the `arm64` arg in apko_image.bzl.
    arm64 = False,
    config = "apko.yaml",
    contents = "@factory_reviewer_lock//:contents",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/reviewer",
    tars = [
        ":reviewer_tar_amd64",
        ":history_tar",
    ],
)
