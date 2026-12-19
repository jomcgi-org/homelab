# gazelle:ignore
load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("@rules_apko//apko:defs.bzl", _apko_image = "apko_image")
load("@rules_shell//shell:sh_test.bzl", "sh_test")

exports_files(
    [
        "busybox/apko.lock.json",
        "busybox/apko.yaml",
        "python3.13/apko.lock.json",
        "python3.13/apko.yaml",
        "static/apko.lock.json",
        "static/apko.yaml",
    ],
    visibility = ["//visibility:public"],
)

# Shared Tier 1 Wolfi base: static (ca-certificates-bundle + tzdata)
_apko_image(
    name = "static_amd64",
    architecture = "x86_64",
    config = "static/apko.yaml",
    contents = "@wolfi_static_base_lock//:contents",
    tag = "latest",
    tags = ["manual"],
)

platform_transition_filegroup(
    name = "static",
    srcs = [":static_amd64"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
    visibility = ["//visibility:public"],
)

sh_test(
    name = "static_lock_test",
    srcs = ["//bazel/tools/oci:verify-apko-lock.sh"],
    args = [
        "$(location static/apko.yaml)",
        "$(location static/apko.lock.json)",
    ],
    data = [
        "static/apko.lock.json",
        "static/apko.yaml",
    ],
)

# Shared Tier 1 Wolfi base: busybox (ca-certificates-bundle + busybox)
_apko_image(
    name = "busybox_amd64",
    architecture = "x86_64",
    config = "busybox/apko.yaml",
    contents = "@wolfi_busybox_base_lock//:contents",
    tag = "latest",
    tags = ["manual"],
)

platform_transition_filegroup(
    name = "busybox",
    srcs = [":busybox_amd64"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
    visibility = ["//visibility:public"],
)

sh_test(
    name = "busybox_lock_test",
    srcs = ["//bazel/tools/oci:verify-apko-lock.sh"],
    args = [
        "$(location busybox/apko.yaml)",
        "$(location busybox/apko.lock.json)",
    ],
    data = [
        "busybox/apko.lock.json",
        "busybox/apko.yaml",
    ],
)

# Shared Tier 1 Wolfi base: python3.13 (ca-certificates-bundle + bash + glibc + libgcc + libstdc++ + python-3.13)
_apko_image(
    name = "python3.13_amd64",
    architecture = "x86_64",
    config = "python3.13/apko.yaml",
    contents = "@wolfi_python313_base_lock//:contents",
    tag = "latest",
    tags = ["manual"],
)

platform_transition_filegroup(
    name = "python3.13",
    srcs = [":python3.13_amd64"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
    visibility = ["//visibility:public"],
)

sh_test(
    name = "python3.13_lock_test",
    srcs = ["//bazel/tools/oci:verify-apko-lock.sh"],
    args = [
        "$(location python3.13/apko.yaml)",
        "$(location python3.13/apko.lock.json)",
    ],
    data = [
        "python3.13/apko.lock.json",
        "python3.13/apko.yaml",
    ],
)
