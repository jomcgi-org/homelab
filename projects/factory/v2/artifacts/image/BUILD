# gazelle:ignore
load("@aspect_bazel_lib//lib:expand_template.bzl", "expand_template")
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("@rules_apko//apko:defs.bzl", _apko_image = "apko_image")
load("@rules_oci//oci:defs.bzl", "oci_image", "oci_push")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/oci:providers.bzl", "oci_image_info")

platform_transition_filegroup(
    name = "artifacts_amd64_bin",
    srcs = ["//projects/factory/v2/artifacts/cmd/artifacts"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

tar(
    name = "artifacts_tar_amd64",
    srcs = [":artifacts_amd64_bin"],
    mtree = ["./usr/local/bin/factory-artifacts type=file content=$(execpath :artifacts_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000"],
)

# Reuse @factory_broker_lock//:contents (same Wolfi packages: ca-certificates-bundle,
# busybox, uid 65532) without adding a duplicate MODULE.bazel lock entry, then
# override the container entrypoint on the layered oci_image.
_apko_image(
    name = "image_base_amd64",
    architecture = "x86_64",
    config = "apko.yaml",
    contents = "@factory_broker_lock//:contents",
    tag = "latest",
    tags = ["manual"],
)

platform_transition_filegroup(
    name = "image_base_amd64_transitioned",
    srcs = [":image_base_amd64"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

oci_image(
    name = "image",
    base = ":image_base_amd64_transitioned",
    entrypoint = ["/usr/local/bin/factory-artifacts"],
    tars = [
        ":artifacts_tar_amd64",
    ],
    user = "65532",
)

expand_template(
    name = "image_stamped_tags",
    out = "image_stamped.tags.txt",
    stamp_substitutions = {
        "{STABLE_IMAGE_TAG}": "{{STABLE_IMAGE_TAG}}",
    },
    template = ["{STABLE_IMAGE_TAG}"],
)

oci_push(
    name = "image.push",
    image = ":image",
    remote_tags = "image_stamped_tags",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/v2/artifacts",
    visibility = ["//bazel/images:__pkg__"],
)

oci_image_info(
    name = "image.info",
    image = ":image",
    image_digest = ":image.digest",
    image_tags = "image_stamped.tags.txt",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/v2/artifacts",
    visibility = ["//visibility:public"],
)

sh_test(
    name = "image_lock_test",
    srcs = ["//bazel/tools/oci:verify-apko-lock.sh"],
    args = [
        "$(location apko.yaml)",
        "$(location apko.lock.json)",
    ],
    data = [
        "apko.lock.json",
        "apko.yaml",
    ],
)
