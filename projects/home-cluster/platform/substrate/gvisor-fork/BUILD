load("//bazel/tools/pytest:defs.bzl", "py_test")

# The staging script runs in a container, not under Bazel; the test reads it
# through the glob below.
# gazelle:exclude assets
# gazelle:exclude code-runner
# gazelle:exclude conformance
# gazelle:exclude latency
# gazelle:exclude x5
# gazelle:exclude xgates

exports_files([
    "arbiter-v2-pool.yaml",
    "bazel-rbe-pool.yaml",
    "coder-v2-pool.yaml",
    "coder-v2-systrap-pool.yaml",
    "conformance-job.yaml",
    "conformance/conformance.py",
    "evaluator-v2-pool.yaml",
    "fable-v2-pool.yaml",
    "intsec-v2-pool.yaml",
    "memory-audit-v2-pool.yaml",
    "orchestrator-v2-pool.yaml",
    "pilot-systrap-pool.yaml",
    "planner-v2-pool.yaml",
    "replay-evaluator-v2-pool.yaml",
    "reviewer-v2-systrap-pool.yaml",
    "storyboard-agent-v2-pool.yaml",
])

filegroup(
    name = "priority_pools",
    srcs = glob(["*-pool.yaml"]),
    visibility = ["//projects/home-cluster/platform/priority:__pkg__"],
)

# The files ../resources renders through its "../gvisor-fork" resource.
filegroup(
    name = "kustomize_inputs",
    srcs = glob([
        "*.yaml",
        "assets/*",
        "conformance/*",
        "x5/*",
    ]) + [
        "//projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision:kustomize_inputs",
        "//projects/home-cluster/platform/substrate/gvisor-fork/factory-v2-provision:kustomize_inputs",
    ],
    visibility = [
        "//projects/home-cluster/platform/image-audit:__pkg__",
        "//projects/home-cluster/platform/network-policy/tests:__pkg__",
        "//projects/home-cluster/platform/substrate/resources:__pkg__",
    ],
)

py_test(
    name = "gvisor_fork_test",
    srcs = ["gvisor_fork_test.py"],
    data = glob([
        "*.yaml",
        "assets/*",
        "conformance/*",
        "latency/*",
        "x5/*",
    ]) + [
        "//projects/home-cluster/platform/substrate/gvisor-fork/code-runner:template.yaml.in",
        "//projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision:kustomize_inputs",
        "//projects/home-cluster/platform/substrate/gvisor-fork/factory-v2-provision:kustomize_inputs",
        "@multitool//tools/kustomize",
    ],
    env = {
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
    },
    shard_count = 4,
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
