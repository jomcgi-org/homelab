"""Verify journald disk cap and peer metrics firewall rules on factory nodes."""

import re
from pathlib import Path

HERE = Path(__file__).parent


def test_journald_drop_in_caps_disk_usage():
    lines = [
        line.strip()
        for line in (HERE / "factory-journald.conf").read_text().splitlines()
        if line.strip() and not line.strip().startswith("#")
    ]
    assert lines == ["[Journal]", "SystemMaxUse=500M"]


def test_installer_and_bootstrap_deploy_journald_cap():
    install_script = (HERE / "install-node.sh").read_text()
    install_cmd = (
        'install -D -m 0644 "${HERE}/factory-journald.conf"'
        " /etc/systemd/journald.conf.d/factory-journald.conf"
    )
    restart_cmd = "systemctl restart systemd-journald"
    assert install_cmd in install_script
    assert restart_cmd in install_script
    assert install_script.index(install_cmd) < install_script.index(restart_cmd)

    bootstrap_script = (HERE / "bootstrap-nodes.sh").read_text()
    assert ",factory-journald.conf," in bootstrap_script


def test_installer_checks_the_firewall_before_it_replaces_the_boot_file():
    script = (HERE / "install-node.sh").read_text()
    peers = 'bash "${HERE}/firewall-peers.sh"\n'  # the file includes them
    check = 'nft -c -f "${HERE}/factory-firewall.nft"\n'
    replace = '"${HERE}/factory-firewall.nft" /etc/factory/firewall.nft\n'
    assert script.index(peers) < script.index(check) < script.index(replace)


def test_firewall_admits_peer_cilium_and_hubble_metrics_ports():
    firewall = (HERE / "factory-firewall.nft").read_text()
    match = re.search(
        r'iifname\s+"enp\*"\s+ip\s+saddr\s+@nodes\s+tcp\s+dport\s+\{([^}]+)\}\s+accept',
        firewall,
    )
    assert match is not None, "missing peer TCP accept rule in factory-firewall.nft"
    ports = {p.strip() for p in match.group(1).split(",") if p.strip()}
    for required in ("9962", "9963", "9965"):
        assert required in ports, f"missing peer metrics port {required}"
