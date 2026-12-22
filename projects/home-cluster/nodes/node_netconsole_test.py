"""Test netconsole sender, receiver, firewall and bootstrap wiring."""

import importlib.util
import os
import socket
import stat
import subprocess
import threading
from pathlib import Path

HERE = Path(__file__).parent
SETUP = (HERE / "netconsole-setup.sh").resolve()
RECV = (HERE / "factory-netconsole-recv.py").resolve()


def make_script(path: Path, body: str) -> Path:
    path.write_text(f"#!/usr/bin/env bash\n{body}\n")
    path.chmod(path.stat().st_mode | stat.S_IXUSR)
    return path


def test_sender_skips_receiver_node(tmp_path):
    modprobe_log = tmp_path / "modprobe.log"
    ip_bin = make_script(
        tmp_path / "ip",
        'echo "local 198.51.100.10 dev lo table local src 198.51.100.10 uid 0"',
    )
    modprobe_bin = make_script(tmp_path / "modprobe", f'echo "$*" >> "{modprobe_log}"')
    dmesg_bin = make_script(tmp_path / "dmesg", "exit 1")

    done = subprocess.run(
        ["bash", str(SETUP)],
        env={
            **os.environ,
            "NETCONSOLE_TARGET_IP": "198.51.100.10",
            "IP_BIN": str(ip_bin),
            "MODPROBE_BIN": str(modprobe_bin),
            "DMESG_BIN": str(dmesg_bin),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert "skipping sender" in done.stdout
    assert not modprobe_log.exists()


def test_sender_loads_netconsole_from_env_file_and_neigh_mac(tmp_path):
    modprobe_log = tmp_path / "modprobe.log"
    dmesg_log = tmp_path / "dmesg.log"
    env_file = tmp_path / "netconsole.env"
    env_file.write_text("NETCONSOLE_TARGET_IP=198.51.100.10\n")
    ip_bin = make_script(
        tmp_path / "ip",
        """
if [[ "$*" == *"route get"* ]]; then
  echo "198.51.100.10 dev enp2s0 src 198.51.100.11 uid 0"
elif [[ "$*" == *"neigh show"* ]]; then
  echo "198.51.100.10 lladdr aa:bb:cc:dd:ee:ff REACHABLE"
fi
""",
    )
    modprobe_bin = make_script(tmp_path / "modprobe", f'echo "$*" >> "{modprobe_log}"')
    dmesg_bin = make_script(tmp_path / "dmesg", f'echo "$*" >> "{dmesg_log}"')

    env = {k: v for k, v in os.environ.items() if not k.startswith("NETCONSOLE_")}
    done = subprocess.run(
        ["bash", str(SETUP)],
        env={
            **env,
            "NETCONSOLE_ENV_FILE": str(env_file),
            "IP_BIN": str(ip_bin),
            "MODPROBE_BIN": str(modprobe_bin),
            "DMESG_BIN": str(dmesg_bin),
            "NETCONSOLE_PARAM_FILE": str(tmp_path / "nonexistent"),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert dmesg_log.read_text().splitlines() == ["-n 6"]
    assert modprobe_log.read_text().splitlines() == [
        "-r netconsole",
        "netconsole netconsole=+6665@198.51.100.11/enp2s0,6666@198.51.100.10/aa:bb:cc:dd:ee:ff",
    ]


def test_sender_is_idempotent_when_already_matching(tmp_path):
    modprobe_log = tmp_path / "modprobe.log"
    param = tmp_path / "netconsole"
    param.write_text(
        "+6665@198.51.100.11/enp2s0,6666@198.51.100.10/aa:bb:cc:dd:ee:ff\n"
    )
    ip_bin = make_script(
        tmp_path / "ip",
        """
if [[ "$*" == *"route get"* ]]; then
  echo "198.51.100.10 dev enp2s0 src 198.51.100.11 uid 0"
elif [[ "$*" == *"neigh show"* ]]; then
  echo "198.51.100.10 lladdr aa:bb:cc:dd:ee:ff REACHABLE"
fi
""",
    )
    modprobe_bin = make_script(tmp_path / "modprobe", f'echo "$*" >> "{modprobe_log}"')
    dmesg_bin = make_script(tmp_path / "dmesg", "true")

    done = subprocess.run(
        ["bash", str(SETUP)],
        env={
            **os.environ,
            "NETCONSOLE_TARGET_IP": "198.51.100.10",
            "IP_BIN": str(ip_bin),
            "MODPROBE_BIN": str(modprobe_bin),
            "DMESG_BIN": str(dmesg_bin),
            "NETCONSOLE_PARAM_FILE": str(param),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert "already active" in done.stdout
    assert not modprobe_log.exists()


def test_sender_waits_for_route_at_boot(tmp_path):
    state = tmp_path / "attempts"
    modprobe_log = tmp_path / "modprobe.log"
    ip_bin = make_script(
        tmp_path / "ip",
        f"""
if [[ "$*" == *"route get"* ]]; then
  if [[ ! -f "{state}" ]]; then
    touch "{state}"
    exit 1
  fi
  echo "198.51.100.10 dev enp2s0 src 198.51.100.11 uid 0"
elif [[ "$*" == *"neigh show"* ]]; then
  echo "198.51.100.10 lladdr aa:bb:cc:dd:ee:ff REACHABLE"
fi
""",
    )
    modprobe_bin = make_script(tmp_path / "modprobe", f'echo "$*" >> "{modprobe_log}"')
    dmesg_bin = make_script(tmp_path / "dmesg", "true")
    sleep_bin = make_script(tmp_path / "sleep", "true")

    done = subprocess.run(
        ["bash", str(SETUP)],
        env={
            **os.environ,
            "NETCONSOLE_TARGET_IP": "198.51.100.10",
            "NETCONSOLE_WAIT_SECONDS": "3",
            "IP_BIN": str(ip_bin),
            "MODPROBE_BIN": str(modprobe_bin),
            "DMESG_BIN": str(dmesg_bin),
            "SLEEP_BIN": str(sleep_bin),
            "NETCONSOLE_PARAM_FILE": str(tmp_path / "nonexistent"),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert (
        "netconsole netconsole=+6665@198.51.100.11/enp2s0,6666@198.51.100.10/aa:bb:cc:dd:ee:ff"
        in modprobe_log.read_text().splitlines()
    )


def test_receiver_sanitizes_and_prints_udp_packet(capsys):
    spec = importlib.util.spec_from_file_location("factory_netconsole_recv", RECV)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)

    probe = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    probe.bind(("127.0.0.1", 0))
    port = probe.getsockname()[1]
    probe.close()

    thread = threading.Thread(
        target=mod.serve, args=("127.0.0.1", port, 1), daemon=True
    )
    thread.start()

    sender = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        for _ in range(20):
            if not thread.is_alive():
                break
            sender.sendto(b"4,123,456,-;r8169 \x1b[31mboom\n", ("127.0.0.1", port))
            thread.join(timeout=0.05)
    finally:
        sender.close()
    thread.join(timeout=2)
    assert not thread.is_alive()
    out = capsys.readouterr().out
    assert "127.0.0.1 4,123,456,-;r8169 \\x1b[31mboom" in out


def test_firewall_units_installer_and_bootstrap_wiring():
    firewall = (HERE / "factory-firewall.nft").read_text()
    assert 'iifname "enp*" ip saddr @nodes udp dport { 6666, 51871 } accept' in firewall

    recv_unit = (HERE / "factory-netconsole-recv.service").read_text()
    assert (
        "ExecStart=/usr/bin/python3 -u /usr/local/libexec/factory-netconsole-recv.py"
        in recv_unit
    )
    assert "DynamicUser=yes" in recv_unit

    send_unit = (HERE / "factory-netconsole.service").read_text()
    assert "ExecStart=/usr/local/libexec/netconsole-setup.sh" in send_unit

    install_script = (HERE / "install-node.sh").read_text()
    assert "factory-netconsole-recv.service" in install_script
    assert "factory-netconsole.service" in install_script
    assert "/etc/factory/netconsole.env" in install_script

    bootstrap_script = (HERE / "bootstrap-nodes.sh").read_text()
    assert (
        ",netconsole-setup.sh,factory-netconsole.service,factory-netconsole-recv.py,factory-netconsole-recv.service,"
        in bootstrap_script
    )
