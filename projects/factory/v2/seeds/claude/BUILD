load("@aspect_bazel_lib//lib:expand_template.bzl", "expand_template")
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@rules_oci//oci:defs.bzl", "oci_image", "oci_push")
load("//bazel/tools/oci:providers.bzl", "oci_image_info")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# Factory v2 static-config Claude seed image (pinned Claude Code 2.1.329, Go,
# Python, mandoline). Layers the pure static turn-agent binary, offline static
# settings.json (disabling cloud plugin and remote skill sync), and /workspace
# + /work directories onto //projects/factory/harness/claude:image.
# gazelle:ignore

tar(
    name = "seed_config_layer",
    srcs = ["settings.json"],
    mtree = [
        "./etc/factory-v2/claude/settings.json type=file mode=0444 content=$(execpath settings.json) uid=0 gid=0 time=1672560000",
        "./workspace type=dir mode=0777 uid=0 gid=0 time=1672560000",
        "./work type=dir mode=0777 uid=0 gid=0 time=1672560000",
    ],
)

oci_image(
    name = "image",
    base = "//projects/factory/harness/claude:image",
    tars = [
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
        "//projects/factory/harness/claude:image",
    ],
    env = {
        "BASE_LAYOUT": "$(rootpath //projects/factory/harness/claude:image)",
        "IMAGE_LAYOUT": "$(rootpath :image)",
    },
    target_compatible_with = [
        "@platforms//os:linux",
        "@platforms//cpu:x86_64",
    ],
    deps = ["@pip//pytest"],
)
