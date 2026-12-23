# The campaign API: the campaign app of //projects/grimoire/api/grimoire behind
# uvicorn, the Grimoire jobs from the same entrypoint, its image and the
# image's import test.
# gazelle:ignore
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/oci:py3_image.bzl", "py3_image")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_venv_binary(
    name = "serve",
    srcs = ["serve.py"],
    # The friends bundle that grimoire.web serves at the root.
    data = ["//projects/grimoire/web/friends:build"],
    main = "serve.py",
    deps = [
        "//projects/grimoire/api/grimoire",
        # app_campaign imports it only when GRIMOIRE_CHAT_ENABLED is true, so
        # nothing else pulls it in (see its BUILD).
        "//projects/grimoire/api/grimoire_chat",
        "@pip//uvicorn",
    ],
)

py_test(
    name = "serve_test",
    srcs = [
        "serve.py",
        "serve_test.py",
    ],
    imports = ["."],
    deps = [
        "//projects/grimoire/api/grimoire",
        "@pip//httpx",
        "@pip//pytest",
        "@pip//uvicorn",
    ],
)

py3_image(
    name = "image",
    # Ubuntu already resolves /bin/bash through /bin -> /usr/bin.
    bash_symlink = False,
    binary = ":serve",
    env = {
        # The grimoire, grimoire_chat and auth packages import from
        # projects/grimoire/api.
        "PYTHONPATH": "/projects/grimoire/campaign/serve.runfiles/_main/projects/grimoire/api:/projects/grimoire/campaign/serve.runfiles/_main",
        "PYTHONDONTWRITEBYTECODE": "1",
        "GRIMOIRE_FRIENDS_WEB_DIR": "/projects/grimoire/campaign/serve.runfiles/_main/projects/grimoire/web/friends/dist",
    },
)

sh_test(
    name = "image_import_test",
    srcs = ["image_import_test.sh"],
    args = [
        "$(rootpath :image_image)",
        "$(rootpath @jq_linux_amd64//:jq)",
    ],
    data = [
        ":image_image",
        "@jq_linux_amd64//:jq",
    ],
    # The test uses the Linux runner's user namespaces, mount and chroot.
    tags = ["no-remote-exec"],
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)
