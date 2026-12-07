load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@rules_go//go:def.bzl", "go_binary", "go_library")

# One wrapper build for each private harness image. Each installs
# /usr/local/bin/mandoline over the real binary in
# //bazel/tools/mandoline:libexec_layer.
# gazelle:ignore

go_library(
    name = "mandoline_lib",
    srcs = ["main.go"],
    importpath = "github.com/jomcgi/homelab/projects/factory/mandoline/wrapper/cmd/mandoline",
    visibility = ["//visibility:private"],
    deps = [
        "//projects/factory/mandoline",
        "//projects/factory/mandoline/telemetry",
        "//projects/factory/mandoline/wrapper",
    ],
)

# Coders on the shared Codex image: read-write. FACTORY_ACTOR_ROLE can
# narrow it to a read-only role.
go_binary(
    name = "mandoline-wrapper-rw",
    embed = [":mandoline_lib"],
    pure = "on",
    x_defs = {
        "main.role": "coder",
        "main.readOnly": "false",
    },
)

# The reviewer image (//projects/factory/reviewer/harness).
go_binary(
    name = "mandoline-wrapper-ro",
    embed = [":mandoline_lib"],
    pure = "on",
    x_defs = {
        "main.role": "reviewer",
        "main.readOnly": "true",
    },
)

# The Claude image (INTSEC audit and planner): read-only, with a longer
# default limit for whole-tree taint and audit runs.
go_binary(
    name = "mandoline-wrapper-ro-intsec",
    embed = [":mandoline_lib"],
    pure = "on",
    x_defs = {
        "main.role": "intsec",
        "main.readOnly": "true",
        "main.timeoutSeconds": "600",
        # Claude actors get the actor JWT on x-api-key.
        "main.telemetryHeader": "x-api-key",
    },
)

tar(
    name = "rw_layer",
    srcs = [":mandoline-wrapper-rw"],
    mtree = ["./usr/local/bin/mandoline type=file mode=0755 content=$(execpath :mandoline-wrapper-rw) uid=0 gid=0 time=1672560000"],
    visibility = ["//projects/factory/harness/codex:__pkg__"],
)

tar(
    name = "ro_layer",
    srcs = [":mandoline-wrapper-ro"],
    mtree = ["./usr/local/bin/mandoline type=file mode=0755 content=$(execpath :mandoline-wrapper-ro) uid=0 gid=0 time=1672560000"],
    visibility = ["//projects/factory/reviewer/harness:__pkg__"],
)

tar(
    name = "ro_intsec_layer",
    srcs = [":mandoline-wrapper-ro-intsec"],
    mtree = ["./usr/local/bin/mandoline type=file mode=0755 content=$(execpath :mandoline-wrapper-ro-intsec) uid=0 gid=0 time=1672560000"],
    visibility = ["//projects/factory/harness/claude:__pkg__"],
)
