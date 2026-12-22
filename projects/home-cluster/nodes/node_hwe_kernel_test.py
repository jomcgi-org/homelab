"""Test hwe-kernel.sh against fake dpkg-query and apt-get binaries."""

import os
import stat
import subprocess
from pathlib import Path

HERE = Path(__file__).parent
SCRIPT = (HERE / "hwe-kernel.sh").resolve()


def make_script(path: Path, body: str) -> Path:
    path.write_text(f"#!/usr/bin/env bash\n{body}\n")
    path.chmod(path.stat().st_mode | stat.S_IXUSR)
    return path


def test_installs_hwe_kernel_when_missing_and_warns_on_ga_kernel(tmp_path):
    apt_log = tmp_path / "apt.log"
    dpkg_query = make_script(tmp_path / "dpkg-query", "exit 1")
    apt_get = make_script(tmp_path / "apt-get", f'echo "$*" >> "{apt_log}"')

    done = subprocess.run(
        ["bash", str(SCRIPT)],
        env={
            **os.environ,
            "DPKG_QUERY_BIN": str(dpkg_query),
            "APT_GET_BIN": str(apt_get),
            "UNAME_R": "6.8.0-155-generic",
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert apt_log.read_text().splitlines() == [
        "-o DPkg::Lock::Timeout=120 update -qq",
        "-o DPkg::Lock::Timeout=120 install -y -qq linux-generic-hwe-24.04",
    ]
    assert "installed linux-generic-hwe-24.04" in done.stdout
    assert "reboot required" in done.stdout


def test_skips_apt_when_already_installed_and_reports_active(tmp_path):
    apt_log = tmp_path / "apt.log"
    dpkg_query = make_script(tmp_path / "dpkg-query", 'printf "install ok installed"')
    apt_get = make_script(tmp_path / "apt-get", f'echo "$*" >> "{apt_log}"')

    done = subprocess.run(
        ["bash", str(SCRIPT)],
        env={
            **os.environ,
            "DPKG_QUERY_BIN": str(dpkg_query),
            "APT_GET_BIN": str(apt_get),
            "UNAME_R": "7.0.0-44-generic",
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert not apt_log.exists()
    assert "already installed" in done.stdout
    assert "running non-GA kernel 7.0.0-44-generic" in done.stdout


def test_installer_and_bootstrap_deploy_hwe_kernel():
    install_script = (HERE / "install-node.sh").read_text()
    bootstrap_script = (HERE / "bootstrap-nodes.sh").read_text()
    assert 'bash "${HERE}/hwe-kernel.sh"' in install_script
    assert ",hwe-kernel.sh," in bootstrap_script
