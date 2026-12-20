"""Run thermal-cap.sh against fake sysfs files and a fake tmpfiles.d directory."""

import os
import subprocess
from pathlib import Path

import pytest

SCRIPT = Path(__file__).with_name("thermal-cap.sh").resolve()
CONF = Path(__file__).with_name("factory-thermal.conf").resolve()


def env_for(tmp_path):
    return {
        **os.environ,
        "INTEL_PSTATE_MAX_PERF": str(tmp_path / "max_perf_pct"),
        "CPUFREQ_EPP_GLOB": str(
            tmp_path / "cpu*" / "cpufreq" / "energy_performance_preference"
        ),
        "TMPFILES_DIR": str(tmp_path / "tmpfiles.d"),
    }


def setup_fake_sysfs(tmp_path, max_perf="100", epp="balance_performance", cpus=2):
    max_perf_file = tmp_path / "max_perf_pct"
    if max_perf is not None:
        max_perf_file.write_text(max_perf + "\n")
    epp_files = []
    for i in range(cpus):
        epp_file = tmp_path / f"cpu{i}" / "cpufreq" / "energy_performance_preference"
        epp_file.parent.mkdir(parents=True, exist_ok=True)
        epp_file.write_text(epp + "\n")
        epp_files.append(epp_file)
    return max_perf_file, epp_files


@pytest.mark.parametrize("before", ["100", "85", "75"])
def test_thermal_cap_writes_max_perf_and_epp_and_installs_boot_config(tmp_path, before):
    max_perf_file, epp_files = setup_fake_sysfs(tmp_path, max_perf=before)
    done = subprocess.run(
        ["bash", str(SCRIPT)],
        env=env_for(tmp_path),
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert max_perf_file.read_text().strip() == "75"
    for epp_file in epp_files:
        assert epp_file.read_text().strip() == "balance_power"
    assert (
        tmp_path / "tmpfiles.d" / "factory-thermal.conf"
    ).read_text() == CONF.read_text()
    assert f"max_perf_pct was {before}, is 75" in done.stdout
    assert "epp=balance_power (2 cpus)" in done.stdout


def test_boot_config_sets_max_perf_pct_and_epp():
    lines = [
        line.split()
        for line in CONF.read_text().splitlines()
        if line.strip() and not line.startswith("#")
    ]
    assert lines == [
        [
            "w-",
            "/sys/devices/system/cpu/intel_pstate/max_perf_pct",
            "-",
            "-",
            "-",
            "-",
            "75",
        ],
        [
            "w-",
            "/sys/devices/system/cpu/cpu*/cpufreq/energy_performance_preference",
            "-",
            "-",
            "-",
            "-",
            "balance_power",
        ],
    ]


def test_second_run_is_idempotent(tmp_path):
    max_perf_file, epp_files = setup_fake_sysfs(tmp_path, max_perf="100")
    first = subprocess.run(
        ["bash", str(SCRIPT)],
        env=env_for(tmp_path),
        capture_output=True,
        text=True,
        check=False,
    )
    assert first.returncode == 0, first.stderr
    second = subprocess.run(
        ["bash", str(SCRIPT)],
        env=env_for(tmp_path),
        capture_output=True,
        text=True,
        check=False,
    )
    assert second.returncode == 0, second.stderr
    assert "max_perf_pct was 75, is 75" in second.stdout
    assert max_perf_file.read_text().strip() == "75"
    for epp_file in epp_files:
        assert epp_file.read_text().strip() == "balance_power"


def test_non_intel_pstate_host_is_not_an_error(tmp_path):
    done = subprocess.run(
        ["bash", str(SCRIPT)],
        env=env_for(tmp_path),
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    assert "installed boot config only" in done.stdout
    assert (tmp_path / "tmpfiles.d" / "factory-thermal.conf").exists()
