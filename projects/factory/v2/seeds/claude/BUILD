load("@aspect_bazel_lib//lib:expand_template.bzl", "expand_template")
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@rules_oci//oci:defs.bzl", "oci_image", "oci_push")
load("//bazel/tools/oci:providers.bzl", "oci_image_info")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# Factory v2 static-config Claude seed image (pinned Claude Code 2.1.329, Go,
# Python, goproxy). Layers the Go/Python toolchains and /usr/local/bin symlinks,
# pure static turn-agent binary, offline static settings.json (disabling cloud
# plugin and remote skill sync), and /workspace + /work directories directly
# onto @claude_harness_linux_amd64 (without the private mandoline layer; v2
# runs push-guard and Semgrep outside the sandbox).
# gazelle:ignore

tar(
    name = "seed_config_layer",
    srcs = ["settings.json"],
    mtree = [
        "./etc/factory-v2/claude/settings.json type=file mode=0444 content=$(execpath settings.json) uid=0 gid=0 time=1672560000",
        "./usr/local/bin/go type=link link=/usr/local/go/bin/go mode=0777 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/gofmt type=link link=/usr/local/go/bin/gofmt mode=0777 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/python type=link link=/opt/python/bin/python3 mode=0777 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/python3 type=link link=/opt/python/bin/python3 mode=0777 uid=0 gid=0 time=1672560000",
        "./workspace type=dir mode=0777 uid=65532 gid=65532 time=1672560000",
        "./work type=dir mode=0777 uid=65532 gid=65532 time=1672560000",
    ],
)

oci_image(
    name = "image",
    base = "@claude_harness_linux_amd64",
    tars = [
        "@intsec_toolchain//:python.tar",
        "@intsec_toolchain//:go.tar",
        "@intsec_toolchain//:goproxy_layers",
        ":seed_config_layer",
        "//projects/factory/v2/turn-agent:layer",
    ],
    visibility = ["//projects/factory/v2:__subpackages__"],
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
    repository = "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/claude",
    visibility = ["//bazel/images:__pkg__"],
)

oci_image_info(
    name = "image.info",
    image = ":image",
    image_digest = ":image.digest",
    image_tags = "image_stamped.tags.txt",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/claude",
    visibility = ["//visibility:public"],
)

py_test(
    name = "seed_image_test",
    srcs = ["seed_image_test.py"],
    data = [
        ":image",
        "@claude_harness_linux_amd64",
        "@intsec_toolchain//:goproxy_layers",
    ],
    env = {
        "BASE_LAYOUT": "$(rootpath @claude_harness_linux_amd64)",
        "GOPROXY_LAYERS": "$(rootpaths @intsec_toolchain//:goproxy_layers)",
        "IMAGE_LAYOUT": "$(rootpath :image)",
    },
    target_compatible_with = [
        "@platforms//os:linux",
        "@platforms//cpu:x86_64",
    ],
    deps = ["@pip//pytest"],
)
