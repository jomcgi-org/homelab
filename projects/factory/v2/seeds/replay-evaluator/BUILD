load("@aspect_bazel_lib//lib:expand_template.bzl", "expand_template")
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@rules_oci//oci:defs.bzl", "oci_image", "oci_push")
load("//bazel/tools/oci:providers.bzl", "oci_image_info")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# Factory v2 replay evaluator seed (HOME-2829): the Claude CLI, turn-agent, the
# judge of the review package and the oracle of the live replay. Its actors reach
# factory-artifacts and factory-broker. seeds/evaluator reaches no
# broker, so neither the CLI nor the oracle goes into that image.
# gazelle:ignore

LINUX_AMD64 = [
    "@platforms//os:linux",
    "@platforms//cpu:x86_64",
]

tar(
    name = "seed_config_layer",
    srcs = ["settings.json"],
    mtree = [
        "./etc/factory-v2/claude/settings.json type=file mode=0444 content=$(execpath settings.json) uid=0 gid=0 time=1672560000",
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
        ":seed_config_layer",
        "//projects/factory/v2/worker/review/evaluator:layer",
        "//projects/factory/reviewer/eval:replay_oracle_layer",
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
    repository = "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/replay-evaluator",
    visibility = ["//bazel/images:__pkg__"],
)

oci_image_info(
    name = "image.info",
    image = ":image",
    image_digest = ":image.digest",
    image_tags = "image_stamped.tags.txt",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/replay-evaluator",
    visibility = ["//visibility:public"],
)

py_test(
    name = "seed_image_test",
    srcs = ["seed_image_test.py"],
    data = [
        ":image",
        "//projects/factory/reviewer/eval:experiment.yaml",
        "@claude_harness_linux_amd64",
    ],
    env = {
        "BASE_LAYOUT": "$(rootpath @claude_harness_linux_amd64)",
        "CONTRACT": "$(rootpath //projects/factory/reviewer/eval:experiment.yaml)",
        "IMAGE_LAYOUT": "$(rootpath :image)",
    },
    target_compatible_with = LINUX_AMD64,
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
