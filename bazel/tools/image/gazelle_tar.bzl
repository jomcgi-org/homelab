"""gazelle_tar - Package the pure-Go homelab-gazelle binary into per-platform tars.

Cross-compiles //:gazelle_binary for linux/amd64, linux/arm64, and darwin/arm64
using rules_go's go_cross_binary and packages each binary at /usr/bin/homelab-gazelle.
"""

load("@rules_go//go:def.bzl", "go_cross_binary")

_PLATFORMS = {
    "linux_amd64": "//bazel/tools/platforms:linux_x86_64",
    "linux_arm64": "//bazel/tools/platforms:linux_aarch64",
    "darwin_arm64": "//bazel/tools/platforms:darwin_aarch64",
}

def gazelle_tar(
        name,
        binary = "//:gazelle_binary",
        binary_name = "homelab-gazelle",
        package_dir = "/usr/bin",
        visibility = None):
    """Package a pure-Go Gazelle binary into per-platform tars.

    Creates:
        :{name}_linux_amd64  - tar with /usr/bin/homelab-gazelle for linux/amd64
        :{name}_linux_arm64  - tar with /usr/bin/homelab-gazelle for linux/arm64
        :{name}_darwin_arm64 - tar with /usr/bin/homelab-gazelle for darwin/arm64
    """
    pkg_dir = package_dir.lstrip("/")
    for platform_key, platform_label in _PLATFORMS.items():
        cross_name = "{name}_bin_{platform}".format(name = name, platform = platform_key)
        go_cross_binary(
            name = cross_name,
            platform = platform_label,
            target = binary,
        )

        native.genrule(
            name = "{name}_{platform}".format(name = name, platform = platform_key),
            srcs = [":" + cross_name],
            outs = ["{name}_{platform}.tar".format(name = name, platform = platform_key)],
            cmd = "\n".join([
                "WORK=$$(mktemp -d)",
                "mkdir -p \"$$WORK/{pkg_dir}\"".format(pkg_dir = pkg_dir),
                "cp -L $(location :{cross}) \"$$WORK/{pkg_dir}/{bin}\"".format(
                    cross = cross_name,
                    pkg_dir = pkg_dir,
                    bin = binary_name,
                ),
                "chmod 0755 \"$$WORK/{pkg_dir}/{bin}\"".format(
                    pkg_dir = pkg_dir,
                    bin = binary_name,
                ),
                "tar -C \"$$WORK\" -cf $@ .",
                "rm -rf \"$$WORK\"",
            ]),
            visibility = visibility,
        )
