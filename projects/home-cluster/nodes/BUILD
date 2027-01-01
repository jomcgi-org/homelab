load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# The test needs installer and unit files as runfiles.
# gazelle:exclude agent_pool_test.py
# gazelle:exclude anonymous_auth_test.py
# gazelle:exclude bootstrap_nodes_test.py
# gazelle:exclude fake_servers.py
# gazelle:exclude install_t3_ate_socket_test.py
# gazelle:exclude install_t3_socket_test.py
# gazelle:exclude node_agent_test.py
# gazelle:exclude node_aspm_off_test.py
# gazelle:exclude node_config_test.py
# gazelle:exclude node_disk_gc_test.py
# gazelle:exclude node_hwe_kernel_test.py
# gazelle:exclude node_journald_firewall_test.py
# gazelle:exclude node_ksm_off_test.py
# gazelle:exclude node_netconsole_test.py
# gazelle:exclude node_thermal_cap_test.py
# gazelle:exclude node_watchdog_test.py
# gazelle:exclude pod_security_baseline_test.py
# gazelle:exclude pod_security_test.py
# gazelle:exclude repo_root_sync_test.py
# gazelle:exclude sync_internal_auth_test.py
# The node installer executes these host helpers outside Bazel.
# gazelle:exclude factory-netconsole-recv.py
# gazelle:exclude factory-session-token-client.py
# gazelle:exclude factory-session-token.py

exports_files(
    [
        "authentication-config.yaml",
        "factory-session-kubeconfig.yaml",
        "factory-session-token-client.py",
        "factory-session-token.py",
        "factory-session-token.socket",
        "factory-session-token@.service",
    ],
    visibility = ["//projects/home-cluster/platform/kube-access/resources:__pkg__"],
)

exports_files(
    ["install-node.sh"],
    visibility = ["//bazel/helm:__pkg__"],
)

# The page /homelab of the site counts the nodes. Its test reads the node lists.
exports_files(
    ["bootstrap-nodes.sh"],
    visibility = ["//projects/jomcgi-site/web:__pkg__"],
)

py_test(
    name = "agent_pool_test",
    srcs = ["agent_pool_test.py"],
    data = [
        "bootstrap-nodes.sh",
        "install-node.sh",
        "k3s-agent-pool.yaml",
        "k3s-config.yaml",
        "k3s-workstation-pool.yaml",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "bootstrap_nodes_test",
    srcs = ["bootstrap_nodes_test.py"],
    data = [
        "bootstrap-nodes.sh",
        "fake_servers.py",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "install_t3_ate_socket_test",
    srcs = ["install_t3_ate_socket_test.py"],
    data = [
        "install-t3-ate-socket.sh",
        "t3-ate-bridge.conf",
        "t3-ate-bridge.service",
        "t3-ate-bridge.socket",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "install_t3_socket_test",
    srcs = ["install_t3_socket_test.py"],
    data = [
        "install-t3-socket.sh",
        "t3-cluster.service",
        "t3-cluster.socket",
        "t3-pair.py",
        "t3-pair.socket",
        "t3-pair@.service",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "t3_pair_test",
    srcs = ["t3_pair_test.py"],
    data = ["t3-pair.py"],
    deps = ["@pip//pytest"],
)

py_test(
    name = "node_disk_gc_test",
    srcs = ["node_disk_gc_test.py"],
    data = [
        "node-disk-gc.sh",
        "scratch-lifecycle.py",
        "scratch-observer.py",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "node_ksm_off_test",
    srcs = ["node_ksm_off_test.py"],
    data = [
        "factory-ksm.conf",
        "factory-ksm-qemu.conf",
        "ksm-off.sh",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "node_agent_test",
    srcs = ["node_agent_test.py"],
    data = [
        "bootstrap-nodes.sh",
        "cap-ate.sh",
        "factory-firewall.nft",
        "firewall-peers.sh",
        "install-node.sh",
        "k3s-agent-config.yaml",
        "k3s-config.yaml",
        "k3s-storage-pool.yaml",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "node_aspm_off_test",
    srcs = ["node_aspm_off_test.py"],
    data = [
        "aspm-off.sh",
        "bootstrap-nodes.sh",
        "factory-aspm.cfg",
        "install-node.sh",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "node_hwe_kernel_test",
    srcs = ["node_hwe_kernel_test.py"],
    data = [
        "bootstrap-nodes.sh",
        "hwe-kernel.sh",
        "install-node.sh",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "node_journald_firewall_test",
    srcs = ["node_journald_firewall_test.py"],
    data = [
        "bootstrap-nodes.sh",
        "factory-firewall.nft",
        "factory-journald.conf",
        "factory-rsyslog-k3s.conf",
        "install-node.sh",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "node_netconsole_test",
    srcs = ["node_netconsole_test.py"],
    data = [
        "bootstrap-nodes.sh",
        "factory-firewall.nft",
        "factory-netconsole.service",
        "factory-netconsole-recv.py",
        "factory-netconsole-recv.service",
        "install-node.sh",
        "netconsole-setup.sh",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "node_thermal_cap_test",
    srcs = ["node_thermal_cap_test.py"],
    data = [
        "bootstrap-nodes.sh",
        "factory-thermal.conf",
        "install-node.sh",
        "thermal-cap.sh",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "node_watchdog_test",
    srcs = ["node_watchdog_test.py"],
    data = [
        "99-factory.conf",
        "bootstrap-nodes.sh",
        "factory-watchdog.conf",
        "factory-watchdog-load.service",
        "install-node.sh",
        "watchdog-load.sh",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "pod_security_test",
    srcs = ["pod_security_test.py"],
    data = [
        "bootstrap-nodes.sh",
        "install-node.sh",
        "k3s-config.yaml",
        "pod-security.yaml",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "node_config_test",
    srcs = ["node_config_test.py"],
    data = [
        "factory-session-memory.conf",
        "install-node.sh",
        "k3s-config.yaml",
        "registries.yaml",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_venv_binary(
    name = "scratch-observer",
    srcs = ["scratch-observer.py"],
    visibility = ["//:__subpackages__"],
)

py_library(
    name = "nodes",
    srcs = [
        "scratch-lifecycle.py",
        "scratch-observer.py",
    ],
    visibility = ["//:__subpackages__"],
)

py_test(
    name = "pod_security_baseline_test",
    srcs = ["pod_security_baseline_test.py"],
    data = [
        "k3s-config.yaml",
        "pod-security.yaml",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "repo_root_sync_test",
    srcs = ["repo_root_sync_test.py"],
    data = [
        "repo-root-sync.service",
        "repo-root-sync.sh",
        "repo-root-sync.timer",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "sync_internal_auth_test",
    srcs = ["sync_internal_auth_test.py"],
    data = [
        "authentication-config.yaml",
        "bootstrap-nodes.sh",
        "sync-internal-auth.sh",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "anonymous_auth_test",
    srcs = ["anonymous_auth_test.py"],
    data = ["k3s-config.yaml"],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
