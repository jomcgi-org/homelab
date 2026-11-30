load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(
    name = "kube_access_test",
    srcs = ["kube_access_test.py"],
    data = [
        "admins.yaml",
        "kustomization.yaml",
        "sessions.yaml",
        "viewers.yaml",
        "//projects:home-cluster/platform/kube-access/check-session-access.sh",
        "//projects/home-cluster/nodes:authentication-config.yaml",
        "//projects/home-cluster/nodes:factory-session-kubeconfig.yaml",
        "//projects/home-cluster/nodes:factory-session-token.py",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
