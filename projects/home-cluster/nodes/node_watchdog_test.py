"""Verify hardware watchdog and lockup-panic hardening on factory nodes."""

from pathlib import Path

HERE = Path(__file__).parent


def parse_sysctl(path: Path) -> dict[str, str]:
    values: dict[str, str] = {}
    for raw in path.read_text().splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        key, _, val = line.partition("=")
        values[key.strip()] = val.strip()
    return values


def test_sysctl_enables_lockup_panic_without_hung_task_panic():
    settings = parse_sysctl(HERE / "99-factory.conf")
    assert settings["kernel.softlockup_panic"] == "1"
    assert settings["kernel.hardlockup_panic"] == "1"
    assert settings["kernel.hung_task_panic"] == "0"
    assert settings["kernel.panic"] == "10"


def test_watchdog_load_unit_and_systemd_drop_in():
    unit_lines = [
        line.strip()
        for line in (HERE / "factory-watchdog-load.service").read_text().splitlines()
        if line.strip() and not line.strip().startswith("#")
    ]
    assert "Type=oneshot" in unit_lines
    assert "ExecStart=/usr/sbin/modprobe iTCO_wdt" in unit_lines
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
    unit_cmd = (
        'install -D -m 0644 "${HERE}/factory-watchdog-load.service"'
        " /etc/systemd/system/factory-watchdog-load.service"
    )
    systemd_cmd = (
        'install -D -m 0644 "${HERE}/factory-watchdog.conf"'
        " /etc/systemd/system.conf.d/factory-watchdog.conf"
    )
    assert "rm -f /etc/modules-load.d/factory-watchdog.conf" in install_script
    assert unit_cmd in install_script
    assert systemd_cmd in install_script
    assert "\nmodprobe iTCO_wdt\n" in install_script
    assert "systemctl enable --quiet factory-watchdog-load.service" in install_script
    # daemon-reload must run after installing the unit and drop-in so systemd arms the watchdog.
    assert install_script.index(systemd_cmd) < install_script.index(
        "systemctl daemon-reload"
    )

    bootstrap_script = (HERE / "bootstrap-nodes.sh").read_text()
    assert ",factory-watchdog-load.service," in bootstrap_script
    assert ",factory-watchdog.conf," in bootstrap_script
    assert ",factory-thermal.conf,thermal-cap.sh," in bootstrap_script
    assert 'bash "${HERE}/thermal-cap.sh"' in install_script
