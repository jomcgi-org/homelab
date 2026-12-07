# The corpus read service: the FastAPI app of //projects/grimoire/api/grimoire
# behind uvicorn, its image and the image's import test.
# gazelle:ignore
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/oci:py3_image.bzl", "py3_image")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")

py_venv_binary(
    name = "serve",
    srcs = ["serve.py"],
    main = "serve.py",
    deps = [
        "//projects/grimoire/api/grimoire",
        "@pip//uvicorn",
    ],
)

py3_image(
    name = "image",
    # Ubuntu already resolves /bin/bash through /bin -> /usr/bin.
    bash_symlink = False,
    binary = ":serve",
    env = {
        # The grimoire and auth packages import from projects/grimoire/api.
        "PYTHONPATH": "/projects/grimoire/corpus/serve.runfiles/_main/projects/grimoire/api:/projects/grimoire/corpus/serve.runfiles/_main",
        "PYTHONDONTWRITEBYTECODE": "1",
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
