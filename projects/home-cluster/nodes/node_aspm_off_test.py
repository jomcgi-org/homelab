"""Test aspm-off.sh and factory-aspm.cfg against a fake grub.d directory."""

import os
import stat
import subprocess
from pathlib import Path

import pytest

HERE = Path(__file__).parent
SCRIPT = (HERE / "aspm-off.sh").resolve()
CONF = (HERE / "factory-aspm.cfg").resolve()


def make_fake_update_grub(tmp_path):
    log = tmp_path / "update-grub.log"
    bin_path = tmp_path / "update-grub"
    bin_path.write_text(f"#!/usr/bin/env bash\necho called >> '{log}'\n")
    bin_path.chmod(bin_path.stat().st_mode | stat.S_IXUSR)
    return bin_path, log


def env_for(tmp_path, update_grub_bin, cmdline_file):
    return {
        **os.environ,
        "GRUB_D_DIR": str(tmp_path / "grub.d"),
        "UPDATE_GRUB_BIN": str(update_grub_bin),
        "PROC_CMDLINE": str(cmdline_file),
    }


@pytest.mark.parametrize(
    ("initial", "expected"),
    [
        ("", "pcie_aspm=force pcie_aspm.policy=performance"),
        ("quiet splash", "quiet splash pcie_aspm=force pcie_aspm.policy=performance"),
    ],
)
def test_grub_drop_in_appends_aspm_flags_under_posix_sh(initial, expected):
    done = subprocess.run(
        [
            "/bin/sh",
            "-eu",
            "-c",
            f'GRUB_CMDLINE_LINUX_DEFAULT="{initial}"; . "{CONF}"; printf "%s" "$GRUB_CMDLINE_LINUX_DEFAULT"',
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert done.stdout == expected


def test_first_run_installs_drop_in_and_runs_update_grub(tmp_path):
    update_grub_bin, log = make_fake_update_grub(tmp_path)
    cmdline = tmp_path / "cmdline"
    cmdline.write_text(
        "BOOT_IMAGE=/vmlinuz root=/dev/mapper/ubuntu--vg-ubuntu--lv ro\n"
    )

    done = subprocess.run(
        ["bash", str(SCRIPT)],
        env=env_for(tmp_path, update_grub_bin, cmdline),
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert (tmp_path / "grub.d" / "99-factory-aspm.cfg").read_text() == CONF.read_text()
    assert log.read_text().splitlines() == ["called"]
    assert "updated GRUB config" in done.stdout
    assert "reboot required" in done.stdout


def test_second_run_is_idempotent_and_skips_update_grub(tmp_path):
    update_grub_bin, log = make_fake_update_grub(tmp_path)
    cmdline = tmp_path / "cmdline"
    cmdline.write_text(
        "BOOT_IMAGE=/vmlinuz ro pcie_aspm=force pcie_aspm.policy=performance\n"
    )
    env = env_for(tmp_path, update_grub_bin, cmdline)

    first = subprocess.run(
        ["bash", str(SCRIPT)], env=env, capture_output=True, text=True, check=False
    )
    assert first.returncode == 0, first.stderr

    second = subprocess.run(
        ["bash", str(SCRIPT)], env=env, capture_output=True, text=True, check=False
    )
    assert second.returncode == 0, second.stderr
    assert log.read_text().splitlines() == ["called"]
    assert "already up to date" in second.stdout
    assert "active in" in second.stdout


def test_stale_drop_in_is_replaced_and_rebuilds_grub(tmp_path):
    update_grub_bin, log = make_fake_update_grub(tmp_path)
    cmdline = tmp_path / "cmdline"
    cmdline.write_text("BOOT_IMAGE=/vmlinuz ro\n")
    grub_d = tmp_path / "grub.d"
    grub_d.mkdir()
    (grub_d / "99-factory-aspm.cfg").write_text("# stale\n")

    done = subprocess.run(
        ["bash", str(SCRIPT)],
        env=env_for(tmp_path, update_grub_bin, cmdline),
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert (grub_d / "99-factory-aspm.cfg").read_text() == CONF.read_text()
    assert log.read_text().splitlines() == ["called"]


def test_missing_update_grub_is_not_an_error(tmp_path):
    cmdline = tmp_path / "cmdline"
    cmdline.write_text("BOOT_IMAGE=/vmlinuz ro\n")

    done = subprocess.run(
        ["bash", str(SCRIPT)],
        env=env_for(tmp_path, tmp_path / "no-such-update-grub", cmdline),
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert (tmp_path / "grub.d" / "99-factory-aspm.cfg").exists()
    assert "skipped GRUB rebuild" in done.stdout


def test_installer_and_bootstrap_deploy_aspm_config():
    install_script = (HERE / "install-node.sh").read_text()
    bootstrap_script = (HERE / "bootstrap-nodes.sh").read_text()
    assert 'bash "${HERE}/aspm-off.sh"' in install_script
    assert ",factory-aspm.cfg,aspm-off.sh," in bootstrap_script
