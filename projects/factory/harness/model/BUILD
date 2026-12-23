load("@aspect_bazel_lib//lib:expand_template.bzl", "expand_template")
load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("@rules_oci//oci:defs.bzl", "oci_image", "oci_push")
load("//bazel/tools/oci:providers.bzl", "oci_image_info")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# The reviewer's model-verifier sidecar image (HOME-1384): Ubuntu (glibc),
# the toolchain's CPython at /opt/python, and the model layer (everystate,
# model-server, factory-model). The Codex harness image has no python3, so
# the sidecar cannot run from it. The chart value reviewer.modelVerifierImage
# selects this image.
# gazelle:ignore

genrule(
    name = "python",
    srcs = ["@rules_python//python:current_py_toolchain"],
    outs = ["python.tar"],
    cmd = "echo $(SRCS) | python3 $(location python_layer.py) $@ $(PYTHON3)",
    toolchains = ["@rules_python//python:current_py_toolchain"],
    tools = ["python_layer.py"],
)

# The image is amd64 on every build host.
platform_transition_filegroup(
    name = "python_layer",
    srcs = [":python"],
    target_platform = "//bazel/tools/platforms:linux_x86_64",
)

oci_image(
    name = "image",
    base = "@python_base_linux_amd64",
    # The sidecar's root filesystem is read-only; /tmp is its emptyDir.
    env = {
        "PYTHONDONTWRITEBYTECODE": "1",
        "TMPDIR": "/tmp",
    },
    tars = [
        ":python_layer",
        "//projects/factory/harness/codex:model_layer",
    ],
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
    repository = "ghcr.io/jomcgi/homelab/projects/factory/harness/model",
    visibility = ["//bazel/images:__pkg__"],
)

oci_image_info(
    name = "image.info",
    image = ":image",
    image_digest = ":image.digest",
    image_tags = "image_stamped.tags.txt",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/harness/model",
    visibility = ["//visibility:public"],
)

py_test(
    name = "model_image_test",
    srcs = ["model_image_test.py"],
    data = [":image"],
    env = {"IMAGE_LAYOUT": "$(rootpath :image)"},
    # Some remote executors refuse a user namespace, so this runs on the CI runner.
    tags = ["no-remote-exec"],
    target_compatible_with = [
        "@platforms//os:linux",
        "@platforms//cpu:x86_64",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "deployment_canary_test",
    srcs = ["model_image_test.py"],
    args = [
        "-k",
        "test_deployed_reviewer",
    ],
    data = [
        "//projects/factory/deploy:deploy_values",
        "//projects/factory/reviewer/review:review_test",
        "@review_model_canary",
    ],
    env = {
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "IMAGE_LAYOUT": "$(rootpath @review_model_canary)",
        "REVIEW_TEST": "$(rootpath //projects/factory/reviewer/review:review_test)",
    },
    # Some remote executors refuse a user namespace, so this runs on the CI runner.
    tags = ["no-remote-exec"],
    target_compatible_with = [
        "@platforms//os:linux",
        "@platforms//cpu:x86_64",
    ],
    deps = ["@pip//pyyaml"],
)
