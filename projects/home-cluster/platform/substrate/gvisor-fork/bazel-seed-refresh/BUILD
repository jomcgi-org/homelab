load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:python_generation_mode file
# refresh.py and seed_entrypoint.py run inside containers, not under Bazel;
# refresh_test.py imports them directly from their paths.
# gazelle:exclude refresh.py
# gazelle:exclude seed_entrypoint.py

filegroup(
    name = "kustomize_inputs",
    srcs = glob([
        "*.yaml",
        "refresh.py",
    ]),
    visibility = [
        "//projects/home-cluster/platform/substrate/gvisor-fork:__pkg__",
        "//projects/home-cluster/platform/substrate/resources:__pkg__",
    ],
)

py_test(
    name = "refresh_test",
    srcs = ["refresh_test.py"],
    data = glob([
        "*.yaml",
        "refresh.py",
        "seed_entrypoint.py",
    ]) + [
        "//projects/home-cluster/platform/substrate/gvisor-fork:bazel-rbe-pool.yaml",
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
