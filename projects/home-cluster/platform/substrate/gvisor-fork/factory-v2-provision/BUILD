load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:python_generation_mode file
# The script runs in a container, not under Bazel; the test imports it from
# its path and reads the manifests through the glob.
# gazelle:exclude provision.py

filegroup(
    name = "kustomize_inputs",
    srcs = glob([
        "*.json",
        "*.yaml",
        "provision.py",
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
        "*.json",
        "*.yaml",
        "provision.py",
    ]) + [
        "//projects/home-cluster/platform/substrate/gvisor-fork:arbiter-v2-pool.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:coder-v2-pool.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:fable-v2-pool.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:intsec-v2-pool.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:memory-audit-v2-pool.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:pilot-systrap-pool.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:planner-v2-pool.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:reviewer-v2-pool.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:storyboard-agent-v2-pool.yaml",
        "@multitool//tools/kustomize",
    ],
    env = {
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
