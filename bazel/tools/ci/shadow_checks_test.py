"""Guards of the shadow PR checks: they skip a cold runner, and they run the
command that warmed the snapshot."""

import os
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


def test_a_tag_refresh_leaves_what_the_jobs_look_for(jobs):
    warm = WARM.read_text()
    assert 'out_root="${BAZEL_OUTPUT_USER_ROOT:-/bazel-out}"' in warm
    assert '"${target_rev}" >"${out_root}/.seed-commit"' in warm
    assert 'homelab-gazelle" /usr/bin/homelab-gazelle\n' in warm
    for job in jobs.values():
        assert "${BAZEL_OUTPUT_USER_ROOT:-/bazel-out}" in script(job)
        assert "${HOMELAB_GAZELLE_BIN:-/usr/bin/homelab-gazelle}" in script(job)


def bazel_command(tmp_path, text, start, end):
    """Run a part of a script with a stand-in for Bazel, and return its last call."""
    call, bazel = tmp_path / "call", tmp_path / "bazel"
    bazel.write_text(f"#!/bin/sh\nprintf '%s\\n' \"$@\" >'{call}'\n")
    bazel.chmod(0o755)
    part = text[text.index(start) : text.index(end)]
    part = part.replace("/usr/local/bin/bazel", str(bazel))
    part = part.replace("/tmp/warm-bazel", str(tmp_path / "warm-bazel"))
    subprocess.run(
        ["bash", "-euc", part],
        cwd=tmp_path,
        env={
            "PATH": os.environ["PATH"],
            "endpoint": "grpc://localhost:1",
            "install_base": "/bazel-install",
            "out_root": "/bazel-out",
            "merge_base": "main",
            "seed_pid": "",
            "INPUT_TARGET": "",
        },
        check=True,
        timeout=60,
    )
    return call.read_text().splitlines()


def test_checks_run_the_command_that_warmed_the_snapshot(jobs, tmp_path):
    # A different startup option restarts the server and loses its state.
    run, warm = script(jobs["shadow-pr-checks"]), WARM.read_text()
    checks = bazel_command(tmp_path, run, 'warm_bazel="', "t_test=")
    assert "test" in checks and "//projects/..." in checks
    assert checks == bazel_command(tmp_path, warm, "bazel_cmd=(", "|| warm_rc=")
