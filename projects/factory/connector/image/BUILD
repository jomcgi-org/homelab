# gazelle:ignore
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("//bazel/tools/oci:wolfi_image.bzl", "wolfi_image")
load("//projects/factory/discord/libs:libs.bzl", "LIBS")

platform_transition_filegroup(
    name = "connector_amd64_bin",
    srcs = ["//projects/factory/connector/cmd/connector"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

# The Discord bridge (projects/factory/discord) ships in this image too and
# runs with its own command, so it needs no image of its own.
platform_transition_filegroup(
    name = "discord_bridge_amd64_bin",
    srcs = ["//projects/factory/discord/cmd/discord-bridge"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

# So does Bosun's artifact MCP server (projects/factory/discord/artifacts).
platform_transition_filegroup(
    name = "bosun_artifacts_amd64_bin",
    srcs = ["//projects/factory/discord/cmd/bosun-artifacts"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

# And its history MCP server (projects/factory/discord/archive).
platform_transition_filegroup(
    name = "bosun_history_amd64_bin",
    srcs = ["//projects/factory/discord/cmd/bosun-history"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

# And Bosun's factory requests MCP server (projects/factory/discord/requests).
platform_transition_filegroup(
    name = "bosun_requests_amd64_bin",
    srcs = ["//projects/factory/discord/cmd/bosun-requests"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

# And the members' read-only notes viewer (projects/factory/discord/notesview).
platform_transition_filegroup(
    name = "bosun_notes_view_amd64_bin",
    srcs = ["//projects/factory/discord/cmd/bosun-notes-view"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

# And the members' read-only Hindsight memory viewer (projects/factory/discord/hindsightview).
platform_transition_filegroup(
    name = "bosun_hindsight_view_amd64_bin",
    srcs = ["//projects/factory/discord/cmd/bosun-hindsight-view"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

# And the read-only cluster observe MCP server (projects/factory/observe).
platform_transition_filegroup(
    name = "factory_observe_amd64_bin",
    srcs = ["//projects/factory/observe/cmd/factory-observe"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

# And the Job that uploads the pinned artifact libraries
# (projects/factory/discord/libs), with the files it uploads.
platform_transition_filegroup(
    name = "bosun_libs_amd64_bin",
    srcs = ["//projects/factory/discord/cmd/bosun-libs"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

tar(
    name = "connector_tar_amd64",
    srcs = [
        ":bosun_artifacts_amd64_bin",
        ":bosun_hindsight_view_amd64_bin",
        ":bosun_history_amd64_bin",
        ":bosun_libs_amd64_bin",
        ":bosun_notes_view_amd64_bin",
        ":bosun_requests_amd64_bin",
        ":connector_amd64_bin",
        ":discord_bridge_amd64_bin",
        ":factory_observe_amd64_bin",
    ] + LIBS.values(),
    mtree = [
        "./usr/local/bin/connector type=file content=$(execpath :connector_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/discord-bridge type=file content=$(execpath :discord_bridge_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/bosun-artifacts type=file content=$(execpath :bosun_artifacts_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/bosun-history type=file content=$(execpath :bosun_history_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/bosun-libs type=file content=$(execpath :bosun_libs_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/bosun-requests type=file content=$(execpath :bosun_requests_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/bosun-notes-view type=file content=$(execpath :bosun_notes_view_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/bosun-hindsight-view type=file content=$(execpath :bosun_hindsight_view_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/factory-observe type=file content=$(execpath :factory_observe_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000",
    ] + [
        "./usr/share/bosun-libs/%s type=file content=$(execpath %s) mode=0644 uid=0 gid=0 time=1672560000" % (name, label)
        for name, label in LIBS.items()
    ],
)

wolfi_image(
    name = "image",
    base = "//bazel/images/bases:busybox",
    entrypoint = ["/usr/local/bin/connector"],
    repository = "ghcr.io/jomcgi/homelab/projects/factory/connector",
    tars = [
        ":connector_tar_amd64",
    ],
)
