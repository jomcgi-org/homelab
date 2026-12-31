load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/image:multitool_tar.bzl", "multitool_tar")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:ignore

CODER_SEEDS = [
    "//projects/factory/v2/seeds/claude:__pkg__",
    "//projects/factory/v2/seeds/codex:__pkg__",
]

# Select the Linux amd64 releases from tools.lock.json even on a cross-build.
multitool_tar(
    name = "native",
    tools = [
        "buildifier",
        "gofumpt",
        "helm",
        "ruff",
        "shellcheck",
        "shfmt",
    ],
)

# pytest's Linux dependencies and the YAML reader for ci lint, from uv.lock.
platform_transition_filegroup(
    name = "wheels",
    srcs = [
        "@pip//iniconfig:whl",
        "@pip//packaging:whl",
        "@pip//pluggy:whl",
        "@pip//pygments:whl",
        "@pip//pytest:whl",
        "@pip//pyyaml:whl",
    ],
    target_platform = "//bazel/tools/platforms:linux_x86_64",
)

py_venv_binary(
    name = "pack_checks",
    srcs = ["check_layer.py"],
)

genrule(
    name = "check_layer",
    srcs = [
        ":native_linux_amd64",
        ":wheels",
        "//bazel/tools/ci",
        "@factory_musl//file",
        "@nodejs_linux_amd64//:node_bin",
        "@python_base_linux_amd64",
    ],
    outs = ["checks.tar.gz"],
    cmd = """
        $(location :pack_checks) $@ $(location :native_linux_amd64) \
            $(location @python_base_linux_amd64) $(location @nodejs_linux_amd64//:node_bin) \
            $(location //bazel/tools/ci:ci) $(location @factory_musl//file) $(locations :wheels)
    """,
    tools = [":pack_checks"],
)

# ci lint requires Prettier even for a change that touches only Go or Python.
filegroup(
    name = "check_layers",
    srcs = [
        ":check_layer",
        "//bazel/tools/image:prettier_tar",
    ],
    visibility = CODER_SEEDS,
)

py_library(
    name = "seed_checks",
    srcs = ["seed_checks.py"],
    imports = ["."],
    visibility = CODER_SEEDS,
)

py_library(
    name = "check_layer_lib",
    srcs = ["check_layer.py"],
    imports = ["."],
)

py_test(
    name = "check_layer_test",
    srcs = ["check_layer_test.py"],
    deps = [":check_layer_lib"],
)
