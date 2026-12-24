# gazelle:ignore
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@aspect_rules_py//py:defs.bzl", "py_test")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/oci:py3_image.bzl", "py3_image")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")

exports_files([
    "requirements.txt",
    "timestral.BUILD",
])

py_venv_binary(
    name = "worker",
    srcs = ["worker.py"],
    main = "worker.py",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = [
        "@capacity_forecast_pip//numpy",
        "@capacity_forecast_pip//torch",
        "@timestral_source//:timestral",
    ],
)

tar(
    name = "model",
    srcs = [
        "@timestral_config//file",
        "@timestral_license//file",
        "@timestral_source//:LICENSE",
        "@timestral_weights//file",
    ],
    mtree = [
        "./model/config.json type=file content=$(execpath @timestral_config//file) mode=0644 uid=0 gid=0 time=1672560000",
        "./model/model.safetensors type=file content=$(execpath @timestral_weights//file) mode=0644 uid=0 gid=0 time=1672560000",
        "./model/LICENSE type=file content=$(execpath @timestral_license//file) mode=0644 uid=0 gid=0 time=1672560000",
        "./model/LICENSE.source type=file content=$(execpath @timestral_source//:LICENSE) mode=0644 uid=0 gid=0 time=1672560000",
    ],
)

py3_image(
    name = "image",
    # Ubuntu already resolves /bin/bash through /bin -> /usr/bin.
    bash_symlink = False,
    binary = ":worker",
    env = {"TIMESTRAL_MODEL_DIR": "/model"},
    tars = [":model"],
)

sh_test(
    name = "inference_test",
    srcs = ["inference_test.sh"],
    args = [
        "$(rootpath :image_image)",
        "$(rootpath @jq_linux_amd64//:jq)",
    ],
    data = [
        ":image_image",
        "@jq_linux_amd64//:jq",
    ],
    # The smoke test uses the Linux runner's user namespaces, mount and chroot.
    tags = ["no-remote-exec"],
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

py_test(
    name = "worker_test",
    srcs = [
        "worker.py",
        "worker_test.py",
    ],
    imports = ["."],
    main = "worker_test.py",
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = [
        "@capacity_forecast_pip//numpy",
        "@capacity_forecast_pip//torch",
        "@timestral_source//:timestral",
    ],
)

py_test(
    name = "backtest_test",
    srcs = [
        "backtest_test.py",
        "worker.py",
    ],
    args = [
        "$(rootpath @timestral_config//file)",
        "$(rootpath @timestral_weights//file)",
    ],
    data = [
        "@timestral_config//file",
        "@timestral_weights//file",
    ],
    imports = ["."],
    main = "backtest_test.py",
    shard_count = 3,
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = [
        "@capacity_forecast_pip//numpy",
        "@capacity_forecast_pip//torch",
        "@timestral_source//:timestral",
    ],
)

sh_test(
    name = "scorecard_test",
    srcs = ["scorecard_test.sh"],
    args = [
        "$(rootpath @promtool_3_15_1_linux_amd64//:binary)",
        "$(rootpath :scorecard_test.yml)",
    ],
    data = [
        "scorecard.rules",
        "scorecard_test.yml",
        "@promtool_3_15_1_linux_amd64//:binary",
    ],
)
