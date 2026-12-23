load("@bazel_skylib//:bzl_library.bzl", "bzl_library")
load("@rules_oci//oci:defs.bzl", "oci_image")
load("//bazel/tools/pytest:defs.bzl", "py_test")
load(":toolchain_test.bzl", "toolchain_test_suite")

# The private Claude+mandoline Harness image (HOME-684): the pinned Claude
# harness plus Semgrep mandoline, Python, Go and a Go module proxy directory,
# for the INTSEC audit binding (HOME-235). CI builds and tests it but does not
# publish it: nothing runs it since factory v1 left (HOME-2506).
# gazelle:ignore

oci_image(
    name = "image",
    base = "@claude_harness_linux_amd64",
    tars = [
        "//bazel/tools/mandoline:libexec_layer",
        "//projects/factory/mandoline/cmd/factory-mandoline:audit_layer",
        # The INTSEC audit's tools (toolchain.bzl): the sandbox has no
        # download egress, so the image holds them.
        "@intsec_toolchain//:python.tar",
        "@intsec_toolchain//:go.tar",
        "@intsec_toolchain//:goproxy_layers",
        # The read-only factory wrapper at /usr/local/bin/mandoline.
        "//projects/factory/mandoline/wrapper/cmd/mandoline:ro_intsec_layer",
    ],
)

py_test(
    name = "harness_image_test",
    srcs = ["harness_image_test.py"],
    data = [
        ":image",
        "//:MODULE.bazel",
        "//:go.mod",
        "@claude_harness_linux_amd64",
        "@intsec_toolchain//:go.tar",
        "@intsec_toolchain//:goproxy_layers",
        "@intsec_toolchain//:python.tar",
    ],
    env = {
        "BASE_LAYOUT": "$(rootpath @claude_harness_linux_amd64)",
        "IMAGE_LAYOUT": "$(rootpath :image)",
        "GO_LAYER": "$(rootpath @intsec_toolchain//:go.tar)",
        "GO_MOD": "$(rootpath //:go.mod)",
        "GOPROXY_LAYERS": "$(rootpaths @intsec_toolchain//:goproxy_layers)",
        "MODULE_BAZEL": "$(rootpath //:MODULE.bazel)",
        "PYTHON_LAYER": "$(rootpath @intsec_toolchain//:python.tar)",
    },
    target_compatible_with = [
        "@platforms//os:linux",
        "@platforms//cpu:x86_64",
    ],
    deps = [
        "@pip//pytest",
    ],
)

toolchain_test_suite(name = "toolchain_test")

bzl_library(
    name = "toolchain",
    srcs = ["toolchain.bzl"],
    visibility = ["//visibility:private"],
)
