load("@rules_oci//oci:defs.bzl", "oci_image")
load("@rules_pkg//pkg:tar.bzl", "pkg_tar")

# The v1 storyboard agent's image. CI builds it but does not publish it: nothing
# runs it since factory v1 left (HOME-2506).
pkg_tar(
    name = "launcher",
    srcs = ["claude"],
    mode = "0755",
    package_dir = "/opt/storyboard/bin",
)

oci_image(
    name = "image",
    base = "@claude_harness_linux_amd64",
    tars = [":launcher"],
)
