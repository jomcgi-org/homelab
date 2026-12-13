load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@rules_oci//oci:defs.bzl", "oci_image", "oci_push")
load("//bazel/tools/oci:providers.bzl", "oci_image_info")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# Factory v2 static-config Codex seed image (pinned Codex 0.169.1).
# Layers the pure static turn-agent binary, offline static config.toml,
# and /workspace + /work mount directories onto //projects/factory/harness/codex:image.
# gazelle:ignore

tar(
    name = "seed_config_layer",
    srcs = ["config.toml"],
    mtree = [
        "./etc/factory-v2/codex/config.toml type=file mode=0444 content=$(execpath config.toml) uid=0 gid=0 time=1672560000",
        "./workspace type=dir mode=0777 uid=0 gid=0 time=1672560000",
        "./work type=dir mode=0777 uid=0 gid=0 time=1672560000",
    ],
)

oci_image(
    name = "image",
    base = "//projects/factory/harness/codex:image",
    tars = [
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
        "//projects/factory/harness/codex:image",
    ],
    env = {
        "BASE_LAYOUT": "$(rootpath //projects/factory/harness/codex:image)",
        "IMAGE_LAYOUT": "$(rootpath :image)",
    },
    target_compatible_with = [
        "@platforms//os:linux",
        "@platforms//cpu:x86_64",
    ],
    deps = ["@pip//pytest"],
)
