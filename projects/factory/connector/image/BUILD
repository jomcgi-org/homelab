# gazelle:ignore
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("//bazel/tools/image:layer_tar.bzl", "layer_tar")
load("//bazel/tools/oci:wolfi_image.bzl", "wolfi_image")
load("//projects/factory/discord/libs:libs.bzl", "LIBS")

# One image holds the programs below. Each workload names its program in
# `command`, so the image has no entrypoint.
#
# Each program has its own layer, so a push uploads only the programs that
# changed. A node unpacks a changed layer and each layer after it, so the
# programs that change most are last.
PROGRAMS = {
    # The Job that uploads the pinned artifact libraries
    # (projects/factory/discord/libs).
    "bosun-libs": "//projects/factory/discord/cmd/bosun-libs",
    # Bosun's artifact MCP server (projects/factory/discord/artifacts).
    "bosun-artifacts": "//projects/factory/discord/cmd/bosun-artifacts",
    # Bosun's factory requests MCP server (projects/factory/discord/requests).
    "bosun-requests": "//projects/factory/discord/cmd/bosun-requests",
    # The members' read-only notes viewer (projects/factory/discord/notesview).
    "bosun-notes-view": "//projects/factory/discord/cmd/bosun-notes-view",
    # Bosun's history MCP server (projects/factory/discord/archive).
    "bosun-history": "//projects/factory/discord/cmd/bosun-history",
    # The web page reader of Bosun's turns (projects/factory/discord/fetch).
    "bosun-fetch": "//projects/factory/discord/cmd/bosun-fetch",
    # The PDF text reader of Bosun's turns (projects/factory/discord/pdf).
    "bosun-pdf": "//projects/factory/discord/cmd/bosun-pdf",
    # The members' read-only Hindsight memory viewer
    # (projects/factory/discord/hindsightview).
    "bosun-hindsight-view": "//projects/factory/discord/cmd/bosun-hindsight-view",
    # The read-only gallery of indexed Discord images.
    "bosun-gallery": "//projects/factory/discord/cmd/bosun-gallery",
    # The read-only cluster observe MCP server (projects/factory/observe).
    "factory-observe": "//projects/factory/observe/cmd/factory-observe",
    # The Discord bridge (projects/factory/discord).
    "discord-bridge": "//projects/factory/discord/cmd/discord-bridge",
}

[
    platform_transition_filegroup(
        name = program + "_amd64_bin",
        srcs = [label],
        target_platform = "@rules_go//go/toolchain:linux_amd64",
    )
    for program, label in PROGRAMS.items()
]

[
    layer_tar(
        name = program + "_layer",
        files = {":{}_amd64_bin".format(program): "/usr/local/bin/" + program},
    )
    for program in PROGRAMS
]

# The files that bosun-libs uploads.
tar(
    name = "libs_layer",
    srcs = LIBS.values(),
    compress = "gzip",
    mtree = [
        "./usr/share/bosun-libs/%s type=file content=$(execpath %s) mode=0644 uid=0 gid=0 time=1672560000" % (name, label)
        for name, label in LIBS.items()
    ],
)

wolfi_image(
    name = "image",
    base = "//bazel/images/bases:busybox",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/connector",
    tars = [":libs_layer"] + [
        ":{}_layer".format(program)
        for program in PROGRAMS
    ],
)
