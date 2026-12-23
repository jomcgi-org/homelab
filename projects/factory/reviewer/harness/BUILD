load("@rules_oci//oci:defs.bzl", "oci_image")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# The reviewer's private harness: the Codex+mandoline image with the
# read-only factory wrapper at /usr/local/bin/mandoline in place of the
# coders' read-write one. The HOME-529 runner stays factory-mandoline.
# The review agent runs /usr/local/bin/factory-model, so this image also
# adds Alpine's python3 (HOME-1384). The base has no python3. CI builds and
# tests it but does not publish it: nothing runs it since factory v1 left
# (HOME-2506).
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
    target_compatible_with = [
        "@platforms//os:linux",
        "@platforms//cpu:x86_64",
    ],
    deps = ["@pip//pytest"],
)
