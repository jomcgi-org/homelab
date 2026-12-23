load("@rules_oci//oci:defs.bzl", "oci_image", "oci_push")
load("//bazel/tools/oci:providers.bzl", "oci_image_info")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# The reviewer's private harness: the Codex+mandoline image with the
# read-only factory wrapper at /usr/local/bin/mandoline in place of the
# coders' read-write one. The HOME-529 runner stays factory-mandoline.
# The review agent runs /usr/local/bin/factory-model, so this image also
# adds Alpine's python3 (HOME-1384). The base has no python3.
# gazelle:ignore

genrule(
    name = "python_layer",
    srcs = [
        "@factory_review_libffi//file",
        "@factory_review_python3//file",
    ],
    outs = ["python.tar"],
    cmd = "python3 $(location apk_layer.py) $@ $(location @factory_review_python3//file) $(location @factory_review_libffi//file)",
    tools = ["apk_layer.py"],
)

oci_image(
    name = "image",
    base = "//projects/factory/harness/codex:image",
    tars = [
        ":python_layer",
        "//projects/factory/mandoline/wrapper/cmd/mandoline:ro_layer",
    ],
)

oci_push(
    name = "image.push",
    image = ":image",
    remote_tags = "//projects/factory/harness/codex:image_stamped_tags",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/reviewer/harness",
    visibility = ["//bazel/images:__pkg__"],
)

oci_image_info(
    name = "image.info",
    image = ":image",
    image_digest = ":image.digest",
    image_tags = "//projects/factory/harness/codex:image_stamped_tags",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/reviewer/harness",
    visibility = ["//visibility:public"],
)

py_test(
    name = "harness_image_test",
    srcs = ["harness_image_test.py"],
    data = [
        ":image",
        "//projects/factory/harness/codex:image",
    ],
    env = {
        "BASE_LAYOUT": "$(rootpath //projects/factory/harness/codex:image)",
        "IMAGE_LAYOUT": "$(rootpath :image)",
    },
    # Some remote executors refuse a user namespace, so this runs on the CI runner.
    tags = ["no-remote-exec"],
    target_compatible_with = [
        "@platforms//os:linux",
        "@platforms//cpu:x86_64",
    ],
    deps = ["@pip//pytest"],
)
