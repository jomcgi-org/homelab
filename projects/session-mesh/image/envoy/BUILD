# gazelle:ignore

load("@aspect_bazel_lib//lib:expand_template.bzl", "expand_template")
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@bazel_skylib//rules:build_test.bzl", "build_test")
load("@rules_go//go:def.bzl", "go_test")
load("@rules_oci//oci:defs.bzl", "oci_image", "oci_push")
load("//bazel/tools/oci:providers.bzl", "oci_image_info")

LINUX_AMD64 = [
    "@platforms//os:linux",
    "@platforms//cpu:x86_64",
]

REPOSITORY = "ghcr.io/jomcgi/homelab/projects/session-mesh/image/envoy"

# Each stat field is set, so the digest does not depend on the executor.
tar(
    name = "module_layer",
    srcs = ["//projects/session-mesh/envoy-module:libmesh_envoy"],
    mtree = [
        "./usr/lib/envoy type=dir mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/lib/envoy/libmesh_envoy.so type=file content=$(execpath //projects/session-mesh/envoy-module:libmesh_envoy) mode=0644 uid=0 gid=0 time=1672560000",
    ],
    target_compatible_with = LINUX_AMD64,
)

# ate-mesh-envoy: the pinned Envoy and the module for its ABI. The entry point,
# the command and the user are those of the base image.
oci_image(
    name = "image",
    base = "@envoy_distroless_linux_amd64",
    env = {"ENVOY_DYNAMIC_MODULES_SEARCH_PATH": "/usr/lib/envoy"},
    labels = {"org.opencontainers.image.title": "ate-mesh-envoy"},
    target_compatible_with = LINUX_AMD64,
    tars = [":module_layer"],
)

build_test(
    name = "image_build_test",
    targets = [":image"],
)

go_test(
    name = "image_test",
    size = "small",
    srcs = ["image_test.go"],
    data = [":image"],
    env = {"IMAGE_LAYOUT": "$(rootpath :image)"},
    rundir = ".",
    target_compatible_with = LINUX_AMD64,
)

expand_template(
    name = "image_stamped_tags",
    out = "image_stamped.tags.txt",
    stamp_substitutions = {"{STABLE_IMAGE_TAG}": "{{STABLE_IMAGE_TAG}}"},
    template = ["{STABLE_IMAGE_TAG}"],
)

oci_push(
    name = "image.push",
    image = ":image",
    remote_tags = ":image_stamped_tags",
    repository = REPOSITORY,
    visibility = ["//bazel/images:__pkg__"],
)

oci_image_info(
    name = "image.info",
    image = ":image",
    image_digest = ":image.digest",
    image_tags = ":image_stamped.tags.txt",
    repository = REPOSITORY,
    visibility = ["//visibility:public"],
)
