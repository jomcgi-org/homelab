load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "kube_access_test",
    srcs = ["kube_access_test.py"],
    data = [
        "admins.yaml",
        "kustomization.yaml",
        "sessions.yaml",
        "viewers.yaml",
        "//projects/home-cluster/nodes:authentication-config.yaml",
        "//projects/home-cluster/nodes:factory-session-kubeconfig.yaml",
        "//projects/home-cluster/nodes:factory-session-token.py",
        "//projects/home-cluster/nodes:factory-session-token.socket",
        "//projects/home-cluster/nodes:factory-session-token-client.py",
        "//projects/home-cluster/nodes:factory-session-token@.service",
        "//projects/home-cluster/platform/kube-access:check-session-access.sh",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
