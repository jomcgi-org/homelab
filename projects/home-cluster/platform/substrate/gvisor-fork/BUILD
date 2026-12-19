load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:python_generation_mode file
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
    "conformance-job.yaml",
    "conformance/conformance.py",
    "fable-v2-pool.yaml",
    "intsec-v2-pool.yaml",
    "memory-audit-v2-pool.yaml",
    "pilot-systrap-pool.yaml",
    "planner-v2-pool.yaml",
    "reviewer-v2-pool.yaml",
    "storyboard-agent-v2-pool.yaml",
])

# The files ../resources renders through its "../gvisor-fork" resource.
filegroup(
    name = "kustomize_inputs",
    srcs = glob([
        "*.yaml",
        "assets/*",
        "conformance/*",
        "x5/*",
    ]) + [
        "//projects/home-cluster/platform/substrate/gvisor-fork/bazel-seed-refresh:kustomize_inputs",
        "//projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision:kustomize_inputs",
        "//projects/home-cluster/platform/substrate/gvisor-fork/factory-v2-provision:kustomize_inputs",
    ],
    visibility = [
        "//projects/home-cluster/platform/image-audit:__pkg__",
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
        "//projects/home-cluster/platform/substrate/gvisor-fork/bazel-seed-refresh:kustomize_inputs",
        "//projects/home-cluster/platform/substrate/gvisor-fork/code-runner:template.yaml.in",
        "//projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision:kustomize_inputs",
        "//projects/home-cluster/platform/substrate/gvisor-fork/factory-v2-provision:kustomize_inputs",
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
