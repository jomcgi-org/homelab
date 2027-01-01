"""Verify the journald and rsyslog disk limits and the firewall on factory nodes."""

import os
import re
import subprocess
from pathlib import Path

import pytest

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


def test_rsyslog_drop_in_drops_only_k3s():
    lines = [
        line
        for line in (HERE / "factory-rsyslog-k3s.conf").read_text().splitlines()
        if line.strip() and not line.startswith("#")
    ]
    assert lines == [
        'if ($programname == "k3s" or $programname == "k3s-agent") then stop'
    ]


def rsyslog_block():
    """The rsyslog step of the installer, which follows the journald step."""
    script = (HERE / "install-node.sh").read_text()
    start = script.index("if [[ -d /etc/rsyslog.d ]]")
    assert script.index("systemctl restart systemd-journald") < start
    return script[start : script.index("\nfi\n", start) + 4]


@pytest.mark.parametrize(
    "case", ["first install", "update", "bad rule", "not running", "no rsyslog"]
)
def test_installer_checks_the_rsyslog_rule_before_it_replaces_the_file(tmp_path, case):
    etc, bin_dir, log = tmp_path / "etc", tmp_path / "bin", tmp_path / "log"
    bin_dir.mkdir()
    log.touch()
    installed = etc / "rsyslog.d/10-factory-k3s.conf"
    if case != "no rsyslog":
        installed.parent.mkdir(parents=True)
        (etc / "rsyslog.conf").write_text("main config\n")
    if case in ("update", "bad rule"):
        installed.write_text("old rule\n")
    shims = {
        # Records what it checks and whether the new rule is already in place.
        "rsyslogd": f'echo "rsyslogd $*" >>{log}\ncat >{tmp_path}/checked\n'
        f"grep -qs programname {installed} && echo early >>{log}\n"
        f"exit {int(case == 'bad rule')}\n",
        "systemctl": f'echo "systemctl $*" >>{log}\n'
        f'[ "$1" != is-active ] || exit {3 if case == "not running" else 0}\n',
    }
    for name, body in shims.items():
        (bin_dir / name).write_text(f"#!/bin/sh\n{body}")
        (bin_dir / name).chmod(0o755)
    block = rsyslog_block().replace("/etc/rsyslog", f"{etc}/rsyslog")
    done = subprocess.run(
        ["bash", "-c", f"set -euo pipefail\n{block}"],
        env={
            **os.environ,
            "HERE": str(HERE),
            "PATH": f"{bin_dir}:{os.environ['PATH']}",
        },
        capture_output=True,
        text=True,
        check=False,
    )
    calls = log.read_text().splitlines()
    if case == "no rsyslog":
        assert done.returncode == 0 and calls == [] and not etc.exists()
        return
    rule = (HERE / "factory-rsyslog-k3s.conf").read_text()
    assert (tmp_path / "checked").read_text() == rule + "main config\n"
    check = "rsyslogd -N1 -f /dev/stdin"
    if case == "bad rule":
        assert done.returncode != 0 and calls == [check]
        assert installed.read_text() == "old rule\n"
        return
    assert done.returncode == 0, done.stderr
    assert installed.read_text() == rule
    reload = ["systemctl reload-or-restart rsyslog"] if case != "not running" else []
    assert calls == [check, "systemctl is-active --quiet rsyslog", *reload]


def test_bootstrap_copies_the_rsyslog_drop_in():
    script = (HERE / "bootstrap-nodes.sh").read_text()
    assert ",factory-rsyslog-k3s.conf," in script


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
