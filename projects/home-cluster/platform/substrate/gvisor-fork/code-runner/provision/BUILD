load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:python_generation_mode file
# The script runs in a container, not under Bazel; the test imports it from
# its path and reads the manifests through the glob.
# gazelle:exclude v3-provision.py
# gazelle:exclude legacy-provision.py
# gazelle:exclude provision.py

filegroup(
    name = "kustomize_inputs",
    srcs = glob([
        "*.yaml",
        "legacy-provision.py",
        "legacy-template.json",
        "provision.py",
        "template.json",
        "v3-provision.py",
        "v3-template.json",
    ]),
    visibility = [
        "//projects/home-cluster/platform/substrate/gvisor-fork:__pkg__",
        "//projects/home-cluster/platform/substrate/resources:__pkg__",
    ],
)

py_test(
    name = "provision_test",
    srcs = ["provision_test.py"],
    data = glob([
        "*.yaml",
        "legacy-provision.py",
        "legacy-template.json",
        "provision.py",
        "template.json",
        "v3-provision.py",
        "v3-template.json",
    ]) + [
        "//projects/home-cluster/platform/substrate/gvisor-fork/code-runner:image_digest",
        "@multitool//tools/kustomize",
    ],
    env = {
        "CODE_RUNNER_DIGEST": "$(rootpath //projects/home-cluster/platform/substrate/gvisor-fork/code-runner:image_digest)",
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
