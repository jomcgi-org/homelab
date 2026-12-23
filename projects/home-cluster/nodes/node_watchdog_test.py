"""Verify hardware watchdog and lockup-panic hardening on factory nodes."""

import os
import stat
import subprocess
from pathlib import Path

import pytest

HERE = Path(__file__).parent
WATCHDOG_LOAD = (HERE / "watchdog-load.sh").resolve()


def parse_sysctl(path: Path) -> dict[str, str]:
    values: dict[str, str] = {}
    for raw in path.read_text().splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        key, _, val = line.partition("=")
        values[key.strip()] = val.strip()
    return values


def make_fake_modprobe(tmp_path: Path, fail_on: str = "") -> tuple[Path, Path]:
    log = tmp_path / "modprobe.log"
    bin_path = tmp_path / "modprobe"
    bin_path.write_text(
        f'#!/usr/bin/env bash\necho "$*" >> "{log}"\n'
        f'if [[ "$1" == "{fail_on}" ]]; then exit 1; fi\n'
    )
    bin_path.chmod(bin_path.stat().st_mode | stat.S_IXUSR)
    return bin_path, log


def test_sysctl_enables_lockup_panic_without_hung_task_panic():
    settings = parse_sysctl(HERE / "99-factory.conf")
    assert settings["kernel.softlockup_panic"] == "1"
    assert settings["kernel.hardlockup_panic"] == "1"
    assert settings["kernel.hung_task_panic"] == "0"
    assert settings["kernel.panic"] == "10"


@pytest.mark.parametrize(
    ("vendor_id", "expected_module"),
    [
        ("GenuineIntel", "iTCO_wdt"),
        ("AuthenticAMD", "sp5100_tco"),
    ],
)
def test_watchdog_load_selects_driver_by_cpu_vendor(
    tmp_path, vendor_id, expected_module
):
    cpuinfo = tmp_path / "cpuinfo"
    cpuinfo.write_text(f"processor\t: 0\nvendor_id\t: {vendor_id}\n")
    modprobe_bin, log = make_fake_modprobe(tmp_path)

    done = subprocess.run(
        ["bash", str(WATCHDOG_LOAD)],
        env={
            **os.environ,
            "CPUINFO_FILE": str(cpuinfo),
            "MODPROBE_BIN": str(modprobe_bin),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert log.read_text().splitlines() == [expected_module]


def test_watchdog_load_falls_back_to_sp5100_when_vendor_unknown(tmp_path):
    cpuinfo = tmp_path / "cpuinfo"
    cpuinfo.write_text("processor\t: 0\nvendor_id\t: OtherVendor\n")
    modprobe_bin, log = make_fake_modprobe(tmp_path, fail_on="iTCO_wdt")

    done = subprocess.run(
        ["bash", str(WATCHDOG_LOAD)],
        env={
            **os.environ,
            "CPUINFO_FILE": str(cpuinfo),
            "MODPROBE_BIN": str(modprobe_bin),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert log.read_text().splitlines() == ["iTCO_wdt", "sp5100_tco"]


def test_watchdog_load_unit_and_systemd_drop_in():
    unit_lines = [
        line.strip()
        for line in (HERE / "factory-watchdog-load.service").read_text().splitlines()
        if line.strip() and not line.strip().startswith("#")
    ]
    assert "Type=oneshot" in unit_lines
    assert "ExecStart=/usr/local/libexec/factory-watchdog-load.sh" in unit_lines
    assert "ExecStartPost=/usr/bin/systemctl --no-block daemon-reload" in unit_lines
    assert "WantedBy=sysinit.target" in unit_lines

    systemd_lines = [
        line.strip()
        for line in (HERE / "factory-watchdog.conf").read_text().splitlines()
        if line.strip() and not line.strip().startswith("#")
    ]
    assert systemd_lines == ["[Manager]", "RuntimeWatchdogSec=60s"]


def test_installer_and_bootstrap_deploy_watchdog_config():
    install_script = (HERE / "install-node.sh").read_text()
    helper_cmd = (
        'install -D -m 0755 "${HERE}/watchdog-load.sh"'
        " /usr/local/libexec/factory-watchdog-load.sh"
    )
    unit_cmd = (
        'install -D -m 0644 "${HERE}/factory-watchdog-load.service"'
        " /etc/systemd/system/factory-watchdog-load.service"
    )
    systemd_cmd = (
        'install -D -m 0644 "${HERE}/factory-watchdog.conf"'
        " /etc/systemd/system.conf.d/factory-watchdog.conf"
    )
    assert "rm -f /etc/modules-load.d/factory-watchdog.conf" in install_script
    assert helper_cmd in install_script
    assert unit_cmd in install_script
    assert systemd_cmd in install_script
    assert 'bash "${HERE}/watchdog-load.sh"' in install_script
    assert "systemctl enable --quiet factory-watchdog-load.service" in install_script
    # daemon-reload must run after installing the unit and drop-in so systemd arms the watchdog.
    assert install_script.index(systemd_cmd) < install_script.index(
        "systemctl daemon-reload"
    )

    bootstrap_script = (HERE / "bootstrap-nodes.sh").read_text()
    assert ",watchdog-load.sh,factory-watchdog-load.service," in bootstrap_script
    assert ",factory-watchdog.conf," in bootstrap_script
    assert ",factory-thermal.conf,thermal-cap.sh," in bootstrap_script
    assert 'bash "${HERE}/thermal-cap.sh"' in install_script
