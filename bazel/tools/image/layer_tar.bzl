"""layer_tar - Package executables into a layer that depends only on their content.

A layer that carries the build time gets a new digest at each cache miss. The
image is then pushed again, and each bootstrap downloads it again.
"""

load("@aspect_bazel_lib//lib:tar.bzl", "tar")

def layer_tar(name, files, visibility = None):
    """Package executables into the gzip-compressed layer `{name}.tar`.

    Args:
        name: Name of the tar target.
        files: Label of each executable, mapped to its absolute path in the image.
        visibility: Visibility of the tar target.
    """
    tar(
        name = name,
        srcs = files.keys(),
        out = name + ".tar",
        compress = "gzip",
        mtree = [
            ".{} type=file content=$(execpath {}) mode=0755 uid=0 gid=0 time=1672560000".format(path, src)
            for src, path in files.items()
        ],
        visibility = visibility,
    )
