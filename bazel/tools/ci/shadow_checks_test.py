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


def step_by_name(job, name):
    (step,) = [s for s in job["steps"] if s["name"] == name]
    return step


def run_step(tmp_path, step, *, seed, gazelle):
    """Run a step's script on a stand-in for a runner."""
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
        ["bash", "-c", step["run"]],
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
    state_step = step_by_name(jobs["shadow-runner"], "Look for the warm seed")
    result, output, summary = run_step(tmp_path, state_step, seed=True, gazelle=True)
    assert result.returncode == 0, result.stderr
    assert output.read_text() == "warm=true\n"
    assert "3164e4df789c" in summary.read_text()


COLD = pytest.mark.parametrize(
    ("seed", "gazelle"), [(False, False), (True, False), (False, True)]
)


@COLD
def test_cold_runner_skips_the_checks(jobs, tmp_path, seed, gazelle):
    state_step = step_by_name(jobs["shadow-runner"], "Look for the warm seed")
    result, output, summary = run_step(tmp_path, state_step, seed=seed, gazelle=gazelle)
    assert result.returncode == 0, result.stderr
    assert output.read_text() == "warm=false\n"
    assert "::warning" in result.stdout
    assert "skipped" in summary.read_text()


def test_single_snapshot_restore_and_honest_cold_skip(jobs):
    # Only one job uses homelab-bazel-fork so each PR restores the 15 GiB
    # snapshot once; a hosted ubuntu-24.04 job reports Shadow PR checks only
    # when warm, so cold runners show Shadow PR checks as skipped (no false pass).
    runner, report = jobs["shadow-runner"], jobs["shadow-pr-checks"]
    assert runner["runs-on"] == "homelab-bazel-fork"
    assert report["runs-on"] == "ubuntu-24.04"
    assert "head.repo.full_name == github.repository" in runner["if"]
    assert runner["outputs"] == {
        "warm": "${{ steps.state.outputs.warm }}",
        "rc": "${{ steps.checks.outputs.rc }}",
    }
    state_step, checks_step = runner["steps"]
    assert state_step["id"] == "state"
    assert checks_step["id"] == "checks"
    assert checks_step["if"] == "steps.state.outputs.warm == 'true'"
    assert report["needs"] == "shadow-runner"
    assert report["if"] == "always() && needs.shadow-runner.outputs.warm == 'true'"


@COLD
def test_checks_job_fails_on_a_cold_runner(jobs, tmp_path, seed, gazelle):
    checks_step = step_by_name(
        jobs["shadow-runner"],
        "Run shadow PR checks on warm gVisor-fork Bazel runner",
    )
    result, _, _ = run_step(tmp_path, checks_step, seed=seed, gazelle=gazelle)
    assert result.returncode == 1
    assert "::error" in result.stdout
    assert not (tmp_path / "ws").exists(), "it stops before it touches the workspace"


def test_a_tag_refresh_leaves_what_the_jobs_look_for(jobs):
    warm = WARM.read_text()
    assert 'out_root="${BAZEL_OUTPUT_USER_ROOT:-/bazel-out}"' in warm
    assert '"${target_rev}" >"${out_root}/.seed-commit"' in warm
    assert 'homelab-gazelle" /usr/bin/homelab-gazelle\n' in warm
    for step in jobs["shadow-runner"]["steps"]:
        assert "${BAZEL_OUTPUT_USER_ROOT:-/bazel-out}" in step["run"]
        assert "${HOMELAB_GAZELLE_BIN:-/usr/bin/homelab-gazelle}" in step["run"]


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
    checks_step = step_by_name(
        jobs["shadow-runner"],
        "Run shadow PR checks on warm gVisor-fork Bazel runner",
    )
    run, warm = checks_step["run"], WARM.read_text()
    checks = bazel_command(tmp_path, run, 'warm_bazel="', "t_test=")
    assert "test" in checks and "//projects/..." in checks
    assert checks == bazel_command(tmp_path, warm, "bazel_cmd=(", "|| warm_rc=")


def test_shadow_workflow_includes_merge_group_and_non_docker_parity_gates(jobs):
    workflow = yaml.safe_load(WORKFLOW.read_text())
    on_block = workflow.get("on", workflow.get(True))
    assert "merge_group" in on_block
    assert workflow["permissions"] == {"contents": "read", "packages": "read"}
    assert "github.event_name == 'merge_group'" in jobs["shadow-runner"]["if"]

    checks_run = step_by_name(
        jobs["shadow-runner"],
        "Run shadow PR checks on warm gVisor-fork Bazel runner",
    )["run"]
    for gate in (
        "pr_content_scan.py",
        "consumer_dns_inventory",
        "check-invariants",
        "test_source_reachability.py",
        "//bazel/tla:drift",
        "activation.go",
        "collector_optin_test",
        "//bazel/images:push_all",
        "mirror-chart.py",
        "check_bundles.py",
        "//bazel/tools/format/invariants:check_invariants",
        "bazel-sync --check",
        "check-publishers.sh",
        "check-migration-ordering.sh",
        "check-commit-msg-ascii.sh",
        "validate-hooks-executable.sh",
        "check_readme_structure.py",
        "//bazel/tools/format/doc_links:check_doc_links",
        "check_helm_deps.py",
        "//bazel/helm/gazelle:gazelle_test",
        "--frozen-lockfile",
        "release_package_test",
    ):
        assert gate in checks_run, f"missing parity gate {gate!r} in shadow workflow"
