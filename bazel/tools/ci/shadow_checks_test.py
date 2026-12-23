"""Guards of the shadow PR checks: they skip a cold runner, and they run the
command that warmed the snapshot."""

import os
import re
import shlex
import subprocess
from pathlib import Path

import pytest
import yaml

ROOT = Path(__file__).parents[3]
WORKFLOW = ROOT / ".github/workflows/pr-checks-bazel-fork-shadow.yml"
WARM = ROOT / (
    "projects/home-cluster/platform/substrate/gvisor-fork/bazel-seed-refresh/bazel-warm.sh"
)


@pytest.fixture(scope="module")
def jobs():
    return yaml.safe_load(WORKFLOW.read_text())["jobs"]


def script(job):
    (step,) = job["steps"]
    return step["run"]


def run_on(tmp_path, job, *, seed, gazelle):
    """Run a job's script on a stand-in for a runner."""
    out_root = tmp_path / "bazel-out"
    out_root.mkdir()
    if seed:
        (out_root / ".seed-commit").write_text("3164e4df789c0eaa9fe1\n")
    binary = tmp_path / "homelab-gazelle"
    if gazelle:
        binary.write_text("#!/bin/sh\n")
        binary.chmod(0o755)
    output, summary = tmp_path / "output", tmp_path / "summary"
    result = subprocess.run(
        ["bash", "-c", script(job)],
        env={
            "PATH": os.environ["PATH"],
            "BAZEL_OUTPUT_USER_ROOT": str(out_root),
            "BAZEL_WARM_WORKSPACE": str(tmp_path / "ws"),
            "HOMELAB_GAZELLE_BIN": str(binary),
            "NATIVELINK_ENDPOINT": "grpc://localhost:1",
            "GITHUB_OUTPUT": str(output),
            "GITHUB_STEP_SUMMARY": str(summary),
        },
        capture_output=True,
        text=True,
        timeout=60,
    )
    return result, output, summary


def test_warm_runner_starts_the_checks(jobs, tmp_path):
    result, output, summary = run_on(
        tmp_path, jobs["runner-state"], seed=True, gazelle=True
    )
    assert result.returncode == 0, result.stderr
    assert output.read_text() == "warm=true\n"
    assert "3164e4df789c" in summary.read_text()


COLD = pytest.mark.parametrize(
    ("seed", "gazelle"), [(False, False), (True, False), (False, True)]
)


@COLD
def test_cold_runner_skips_the_checks(jobs, tmp_path, seed, gazelle):
    result, output, summary = run_on(
        tmp_path, jobs["runner-state"], seed=seed, gazelle=gazelle
    )
    assert result.returncode == 0, result.stderr
    assert output.read_text() == "warm=false\n"
    assert "::warning" in result.stdout
    assert "skipped" in summary.read_text()


def test_checks_wait_for_a_warm_runner(jobs):
    state, checks = jobs["runner-state"], jobs["shadow-pr-checks"]
    assert state["runs-on"] == checks["runs-on"]
    assert state["outputs"]["warm"] == "${{ steps.state.outputs.warm }}"
    assert checks["needs"] == "runner-state"
    assert checks["if"] == "needs.runner-state.outputs.warm == 'true'"
    # The guard against pull requests from forks also protects the checks job.
    assert "head.repo.full_name == github.repository" in state["if"]


@COLD
def test_checks_job_fails_on_a_cold_runner(jobs, tmp_path, seed, gazelle):
    result, _, _ = run_on(
        tmp_path, jobs["shadow-pr-checks"], seed=seed, gazelle=gazelle
    )
    assert result.returncode == 1
    assert "::error" in result.stdout
    assert not (tmp_path / "ws").exists(), "it stops before it touches the workspace"


def words(pattern, text):
    (block,) = re.findall(pattern, text, re.S)
    return shlex.split(block.replace("\\\n", " "), comments=True)


def test_checks_run_the_command_that_warmed_the_snapshot(jobs):
    run, warm = script(jobs["shadow-pr-checks"]), WARM.read_text()
    # A different startup option restarts the server and loses its state.
    assert words(r'exec (/usr/local/bin/bazel .*?)"\\\$@"', run) == words(
        r"bazel_cmd=\((.*?)\n\)", warm
    )
    assert words(r"test_flags=\((.*?)\n\)", run) + words(
        r"test_targets=\(\n(.*?)\n  \)", run
    ) == words(r'"\$\{bazel_cmd\[@\]\}" test (.*?)\|\| warm_rc=', warm)
