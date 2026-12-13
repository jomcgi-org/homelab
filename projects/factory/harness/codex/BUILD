load("@aspect_bazel_lib//lib:expand_template.bzl", "expand_template")
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@rules_go//go:def.bzl", "go_binary")
load("@rules_oci//oci:defs.bzl", "oci_image", "oci_push")
load("//bazel/tools/oci:providers.bzl", "oci_image_info")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# The private Codex+mandoline Harness image (HOME-530, HOME-652): the pinned
# Codex harness plus Semgrep mandoline, shared by the reviewer and coders.
# /usr/local/bin/mandoline is the read-write factory wrapper; the reviewer
# image replaces it with the read-only one. Push
# it only to a private package. The chart values reviewer.harnessImage and
# repositories[].harnessImage select it; deploy values leave them empty until
# the mandoline runner (HOME-529), its turn-on (HOME-531, HOME-653) and the
# push guard (HOME-651) land.
# gazelle:ignore

go_binary(
    name = "relay",
    srcs = ["relay.go"],
    pure = "on",
)

genrule(
    name = "explorer_layer",
    srcs = [
        ":relay",
        "offload",
        "pi",
        "@factory_bwrap//file",
        "@factory_explorer_busybox//file",
        "@factory_libcap//file",
        "@factory_pi//file",
        "@factory_musl//file",
        "@python_base_linux_amd64",
    ],
    outs = ["explorer.tar"],
    cmd = "python3 $(location build_layer.py) $@ $(location @factory_pi//file) $(location @python_base_linux_amd64) $(location @factory_bwrap//file) $(location @factory_explorer_busybox//file) $(location @factory_libcap//file) $(location @factory_musl//file) $(location pi) $(location offload) $(location :relay) $(location @factory_patchelf//:bin/patchelf)",
    tools = [
        "build_layer.py",
        "@factory_patchelf//:bin/patchelf",
    ],
    visibility = ["//projects/factory/v2/seeds/codex:__pkg__"],
)

exports_files(
    [
        "factory-model",
        "model-server",
    ],
    visibility = ["//projects/factory/reviewer/review:__pkg__"],
)

tar(
    name = "catalog_layer",
    srcs = [
        "config.toml",
        "@factory_codex_catalog//file",
    ],
    mtree = [
        "./etc/codex/config.toml type=file mode=0444 content=$(execpath config.toml) uid=0 gid=0 time=1672560000",
        "./etc/codex/models.json type=file mode=0444 content=$(execpath @factory_codex_catalog//file) uid=0 gid=0 time=1672560000",
    ],
    visibility = ["//projects/factory/v2/seeds/codex:__pkg__"],
)

tar(
    name = "model_layer",
    srcs = [
        "factory-model",
        "model-server",
        "@everystate_linux_amd64//:everystate",
    ],
    mtree = [
        "./usr/local/bin/everystate type=file mode=0755 content=$(execpath @everystate_linux_amd64//:everystate) uid=0 gid=0 time=1672560000",
        "./usr/local/bin/model-server type=file mode=0755 content=$(execpath model-server) uid=0 gid=0 time=1672560000",
        "./usr/local/bin/factory-model type=file mode=0755 content=$(execpath factory-model) uid=0 gid=0 time=1672560000",
    ],
    visibility = [
        "//projects/factory/harness/model:__pkg__",
        "//projects/factory/v2/seeds/codex:__pkg__",
    ],
)

oci_image(
    name = "image",
    base = "@codex_harness_linux_amd64",
    tars = [
        ":catalog_layer",
        ":model_layer",
        ":explorer_layer",
        "//bazel/tools/mandoline:libexec_layer",
        "//projects/factory/mandoline/cmd/factory-mandoline:diff_layer",
        "//projects/factory/mandoline/wrapper/cmd/mandoline:rw_layer",
    ],
    visibility = [
        "//projects/factory/reviewer/harness:__pkg__",
        "//projects/factory/v2/seeds/codex:__pkg__",
    ],
)

expand_template(
    name = "image_stamped_tags",
    out = "image_stamped.tags.txt",
    stamp_substitutions = {
        "{STABLE_IMAGE_TAG}": "{{STABLE_IMAGE_TAG}}",
    },
    template = ["{STABLE_IMAGE_TAG}"],
    visibility = [
        "//projects/factory/reviewer/harness:__pkg__",
        "//projects/factory/v2/seeds/codex:__pkg__",
    ],
)

# The package owner verified this destination was absent and approved its
# first private publication.
# https://github.com/jomcgi-org/homelab/pull/8455#issuecomment-7055830336
# GHCR assigns private visibility on first publication.
oci_push(
    name = "image.push",
    image = ":image",
    remote_tags = "image_stamped_tags",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/harness/codex",
    visibility = ["//bazel/images:__pkg__"],
)

oci_image_info(
    name = "image.info",
    image = ":image",
    image_digest = ":image.digest",
    image_tags = "image_stamped.tags.txt",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/harness/codex",
    visibility = ["//visibility:public"],
)

py_test(
    name = "harness_image_test",
    srcs = ["harness_image_test.py"],
    data = [
        ":image",
        "//:MODULE.bazel",
        "//projects/factory/deploy:deploy_values",
        "@codex_harness_linux_amd64",
    ],
    env = {
        "BASE_LAYOUT": "$(rootpath @codex_harness_linux_amd64)",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "IMAGE_LAYOUT": "$(rootpath :image)",
        "MODULE_BAZEL": "$(rootpath //:MODULE.bazel)",
    },
    # The offload probe creates user and mount namespaces on the Linux workflow VM.
    tags = ["no-remote-exec"],
    target_compatible_with = [
        "@platforms//os:linux",
        "@platforms//cpu:x86_64",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
