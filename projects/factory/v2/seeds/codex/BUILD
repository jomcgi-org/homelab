load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@rules_oci//oci:defs.bzl", "oci_image", "oci_push")
load("//bazel/tools/oci:providers.bzl", "oci_image_info")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# Factory v2 static-config Codex seed image (pinned Codex 0.169.1, Go, Python,
# goproxy). Layers the Codex catalog, factory-model, explorer tools, Go/Python
# toolchains and /usr/local/bin symlinks, pure static turn-agent binary, offline
# static config.toml, and /workspace + /work directories directly onto
# @codex_harness_linux_amd64 (without the private mandoline layer; v2 runs
# push-guard and Semgrep outside the sandbox).
# gazelle:ignore

tar(
    name = "seed_config_layer",
    srcs = ["config.toml"],
    mtree = [
        "./etc/factory-v2/codex/config.toml type=file mode=0444 content=$(execpath config.toml) uid=0 gid=0 time=1672560000",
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
    base = "@codex_harness_linux_amd64",
    tars = [
        "//projects/factory/harness/codex:catalog_layer",
        "//projects/factory/harness/codex:model_layer",
        "//projects/factory/harness/codex:explorer_layer",
        "@intsec_toolchain//:python.tar",
        "@intsec_toolchain//:go.tar",
        "@intsec_toolchain//:goproxy_layers",
        ":seed_config_layer",
        "//projects/factory/v2/turn-agent:layer",
    ],
    visibility = ["//projects/factory/v2:__subpackages__"],
)

oci_push(
    name = "image.push",
    image = ":image",
    remote_tags = "//projects/factory/harness/codex:image_stamped_tags",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/codex",
    visibility = ["//bazel/images:__pkg__"],
)

oci_image_info(
    name = "image.info",
    image = ":image",
    image_digest = ":image.digest",
    image_tags = "//projects/factory/harness/codex:image_stamped_tags",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/codex",
    visibility = ["//visibility:public"],
)

py_test(
    name = "seed_image_test",
    srcs = ["seed_image_test.py"],
    data = [
        ":image",
        "@codex_harness_linux_amd64",
        "@intsec_toolchain//:goproxy_layers",
    ],
    env = {
        "BASE_LAYOUT": "$(rootpath @codex_harness_linux_amd64)",
        "GOPROXY_LAYERS": "$(rootpaths @intsec_toolchain//:goproxy_layers)",
        "IMAGE_LAYOUT": "$(rootpath :image)",
    },
    target_compatible_with = [
        "@platforms//os:linux",
        "@platforms//cpu:x86_64",
    ],
    deps = ["@pip//pytest"],
)
