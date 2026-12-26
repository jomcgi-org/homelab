"""Verify k3s agent node configuration, installer mode, bootstrap and firewall peers."""

import os
import subprocess
from pathlib import Path

import pytest
import yaml

HERE = Path(__file__).parent
FIREWALL_PEERS = (HERE / "firewall-peers.sh").resolve()

SERVER_ONLY_KEYS = {
    "tls-san",
    "disable",
    "flannel-backend",
    "disable-network-policy",
    "disable-kube-proxy",
    "secrets-encryption",
    "embedded-registry",
    "etcd-snapshot-schedule-cron",
    "etcd-snapshot-retention",
    "kube-apiserver-arg",
}


def test_agent_config_has_no_server_only_keys_and_matches_kubelet_args():
    server_cfg = yaml.safe_load((HERE / "k3s-config.yaml").read_text())
    agent_cfg = yaml.safe_load((HERE / "k3s-agent-config.yaml").read_text())

    assert SERVER_ONLY_KEYS.isdisjoint(agent_cfg.keys())
    assert set(agent_cfg.keys()) == {"kubelet-arg"}
    assert agent_cfg["kubelet-arg"] == server_cfg["kubelet-arg"]


def test_installer_supports_agent_mode_and_agent_systemd_unit():
    script = (HERE / "install-node.sh").read_text()

    assert "join | agent)" in script
    assert 'K3S_SERVICE="k3s-agent"' in script
    assert 'K3S_SERVICE="${K3S_SERVICE}" bash "${HERE}/cap-ate.sh"' in script
    assert 'bash "${HERE}/firewall-peers.sh"' in script
    assert (
        'install -m 0600 "${HERE}/k3s-agent-config.yaml" /etc/rancher/k3s/config.yaml'
        in script
    )
    assert (
        'install -D -m 0644 "${HERE}/k3s-gogc.conf" '
        '"/etc/systemd/system/${K3S_SERVICE}.service.d/10-gogc.conf"'
    ) in script
    assert (
        'install -D -m 0644 "${HERE}/k3s-io.conf" '
        '"/etc/systemd/system/${K3S_SERVICE}.service.d/30-io.conf.disabled"'
    ) in script
    assert 'sh "${tmp}/install.sh" agent --server "${SERVER}"' in script
    assert script.index("sha256sum -c") < script.index(
        'sh "${tmp}/install.sh" agent --server "${SERVER}"'
    )


def test_cap_ate_writes_drop_in_for_selected_k3s_service():
    script = (HERE / "cap-ate.sh").read_text()
    assert 'k3s_service="${K3S_SERVICE:-k3s}"' in script
    assert '"/etc/systemd/system/${k3s_service}.service.d/20-ate.conf"' in script
    assert 'chmod 0755 "$state"' in script


def test_bootstrap_copies_agent_config_and_joins_agents_without_internal_auth():
    script = (HERE / "bootstrap-nodes.sh").read_text()

    assert ",k3s-agent-config.yaml," in script
    assert ",k3s-storage-pool.yaml," in script
    assert ",firewall-peers.sh," in script
    assert 'read -r -a AGENTS <<<"${AGENTS-worker-1 worker-2}"' in script
    assert 'read -r -a STORAGE_NODES <<<"${STORAGE_NODES-storage-1}"' in script
    assert "k3s token create --ttl 1h" in script
    assert "install-node.sh agent https://${FIRST_IP}:6443" in script
    assert (
        "FACTORY_AGENT_NODE=false FACTORY_STORAGE_NODE=true bash /tmp/factory-node/install-node.sh agent"
        in script
    )
    assert (
        'NODES="${FIRST} ${JOINERS[*]}" bash "${HERE}/sync-internal-auth.sh"' in script
    )


def test_storage_pool_drop_in_sets_storage_label_and_prefer_no_schedule_taint():
    assert yaml.safe_load((HERE / "k3s-storage-pool.yaml").read_text()) == {
        "node-label": ["factory.jomcgi.dev/storage=true"],
        "node-taint": ["factory.jomcgi.dev/storage=true:PreferNoSchedule"],
    }
    install_script = (HERE / "install-node.sh").read_text()
    assert (
        'install -m 0600 "${HERE}/k3s-storage-pool.yaml" /etc/rancher/k3s/config.yaml.d/50-storage-pool.yaml'
        in install_script
    )


def test_firewall_separates_agents_set_without_etcd_ports():
    firewall = (HERE / "factory-firewall.nft").read_text()
    assert 'include "/etc/factory/firewall-peers.d/*.nft"' in firewall
    assert "set agents {" in firewall
    assert (
        'iifname "enp*" ip saddr @agents tcp dport { 22, 4240, 5001, 6443, 9962, 9963, 9965, 10250 } accept'
        in firewall
    )
    for line in firewall.splitlines():
        if "@agents" in line:
            assert "2379" not in line and "2380" not in line


def test_firewall_peers_writes_deduped_ipv4_elements_and_cleans_up_when_empty(tmp_path):
    peers_dir = tmp_path / "firewall-peers.d"
    peers_file = peers_dir / "10-agents.nft"

    done = subprocess.run(
        ["bash", str(FIREWALL_PEERS)],
        env={
            **os.environ,
            "PEERS_DIR": str(peers_dir),
            "FACTORY_EXTRA_NODE_IPS": "198.51.100.10, 198.51.100.11 198.51.100.10",
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert peers_file.read_text() == (
        "add element inet factory_fw agents { 198.51.100.10, 198.51.100.11 }\n"
    )

    cleared = subprocess.run(
        ["bash", str(FIREWALL_PEERS)],
        env={
            **os.environ,
            "PEERS_DIR": str(peers_dir),
            "FACTORY_EXTRA_NODE_IPS": "",
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert cleared.returncode == 0, cleared.stderr
    assert not peers_file.exists()


@pytest.mark.parametrize(
    "bad_input",
    [
        "198.51.100.999",
        "worker-1",
        "198.51.100.10; delete table inet factory_fw",
        "2001:db8::1",
        "198.51.100.0/24",
    ],
)
def test_firewall_peers_rejects_invalid_ipv4_entries(tmp_path, bad_input):
    peers_dir = tmp_path / "firewall-peers.d"
    done = subprocess.run(
        ["bash", str(FIREWALL_PEERS)],
        env={
            **os.environ,
            "PEERS_DIR": str(peers_dir),
            "FACTORY_EXTRA_NODE_IPS": bad_input,
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode != 0
    assert not (peers_dir / "10-agents.nft").exists()
