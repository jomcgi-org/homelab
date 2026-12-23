"""multitool_tar - Package multitool binaries into per-platform tars.

Reads the multitool lockfile to discover per-platform binary repos and packages
them into tars at a given directory (default /usr/bin/) for each target platform.

This avoids platform transitions entirely by directly referencing the per-platform
repos that rules_multitool already creates (e.g., @multitool.helm.linux_x86_64).
"""

load(":layer_tar.bzl", "layer_tar")

# Map from our platform keys to multitool lockfile os/cpu values.
_PLATFORMS = {
    "linux_amd64": {"os": "linux", "cpu": "x86_64"},
    "linux_arm64": {"os": "linux", "cpu": "arm64"},
    "darwin_arm64": {"os": "macos", "cpu": "arm64"},
}

def _tool_src(hub_name, tool_name, os, cpu):
    """Returns the label for a multitool per-platform binary."""
    return "@@{hub}.{tool}.{os}_{cpu}//tools/{tool}:{os}_{cpu}_executable".format(
        hub = Label("@%s//:BUILD.bazel" % hub_name).repo_name,
        tool = tool_name,
        os = os,
        cpu = cpu,
    )

def multitool_tar(name, tools, package_dir = "/usr/bin", hub_name = "multitool", visibility = None):
    """Package multitool binaries into per-platform tars.

    For each platform (linux_amd64, linux_arm64, darwin_arm64), creates a tar
    containing all requested tool binaries at the specified package_dir.

    Args:
        name: Base name for the generated targets.
        tools: List of tool names from the multitool lockfile (e.g., ["helm", "crane"]).
        package_dir: Directory to place binaries in the tar. Default: /usr/bin
        hub_name: Name of the multitool hub. Default: multitool
        visibility: Visibility of the generated targets.

    Creates:
        :{name}_linux_amd64 - tar with all tool binaries for linux/amd64
        :{name}_linux_arm64 - tar with all tool binaries for linux/arm64
        :{name}_darwin_arm64 - tar with all tool binaries for darwin/arm64
    """
    for platform_key, platform in _PLATFORMS.items():
        layer_tar(
            name = name + "_" + platform_key,
            files = {
                _tool_src(hub_name, tool, platform["os"], platform["cpu"]): package_dir + "/" + tool
                for tool in tools
            },
            visibility = visibility,
        )
