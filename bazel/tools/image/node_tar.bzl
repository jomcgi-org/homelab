"""node_tar - Package Node.js binary into per-platform tars.

Creates per-platform tars containing the Node.js binary at /usr/bin/node,
sourced from the platform-specific @nodejs_<platform> repos registered
by rules_nodejs in MODULE.bazel.
"""

load(":layer_tar.bzl", "layer_tar")

# Map from our platform keys to rules_nodejs repo suffixes.
_PLATFORMS = {
    "linux_amd64": "linux_amd64",
    "linux_arm64": "linux_arm64",
    "darwin_arm64": "darwin_arm64",
}

def node_tar(name, package_dir = "/usr/bin", visibility = None):
    """Package the Node.js binary into per-platform tars.

    For each platform, creates a tar containing the node binary at package_dir/node.

    Args:
        name: Base name for the generated targets.
        package_dir: Directory to place the binary in the tar. Default: /usr/bin
        visibility: Visibility of the generated targets.

    Creates:
        :{name}_linux_amd64 - tar with node binary for linux/amd64
        :{name}_linux_arm64 - tar with node binary for linux/arm64
        :{name}_darwin_arm64 - tar with node binary for darwin/arm64
    """
    for platform_key, repo_suffix in _PLATFORMS.items():
        layer_tar(
            name = name + "_" + platform_key,
            files = {"@nodejs_{}//:node_bin".format(repo_suffix): package_dir + "/node"},
            visibility = visibility,
        )
