load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("//bazel/tools/js:exec_filegroup.bzl", "exec_filegroup")
load("//bazel/tools/oci:wolfi_image.bzl", "wolfi_image")

platform_transition_filegroup(
    name = "server",
    srcs = ["//projects/home-manager/cmd/home-manager"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

tar(
    name = "server_tar",
    srcs = [":server"],
    mtree = [
        "./usr/local/bin/home-manager type=file content=$(execpath :server) mode=0755 uid=0 gid=0 time=1672560000",
    ],
)

exec_filegroup(
    name = "web_dist",
    src = "//projects/home-manager/web:build",
)

genrule(
    name = "web_tar",
    srcs = [":web_dist"],
    outs = ["web.tar"],
    cmd = """
        test -s "$(location :web_dist)/index.html"
        tar -C "$(location :web_dist)" --dereference --sort=name --mtime=@1672560000 \
            --owner=65532 --group=65532 --numeric-owner --mode=u=rwX,go=rX --format=gnu \
            --transform='s,^\\.,app/web,' -cf "$@" .
    """,
)

# wolfi_image builds linux/amd64 only.
wolfi_image(
    name = "image",
    base = "//bazel/images/bases:static",
    enable_build_test = True,
    entrypoint = ["/usr/local/bin/home-manager"],
    repository = "ghcr.io/jomcgi/homelab/projects/home-manager",
    tars = [
        ":server_tar",
        ":web_tar",
    ],
    user = "65532",
)
