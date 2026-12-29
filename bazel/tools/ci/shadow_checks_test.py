"""Guards of the required PR checks: they fail closed on a cold runner, and
they run the exact command that warmed the snapshot."""

import os
import re
import subprocess
from pathlib import Path

import pytest
import yaml

ROOT = Path(__file__).parents[3]
WORKFLOW = ROOT / ".github/workflows/pr-checks.yml"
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


def test_warm_runner_passes_seed_verification(jobs, tmp_path):
    state_step = step_by_name(jobs["pr-checks"], "Verify warm seed")
    result, _, summary = run_step(tmp_path, state_step, seed=True, gazelle=True)
    assert result.returncode == 0, result.stderr
    assert "3164e4df789c" in summary.read_text()


COLD = pytest.mark.parametrize(
    ("seed", "gazelle"), [(False, False), (True, False), (False, True)]
)


@COLD
def test_cold_runner_fails_closed(jobs, tmp_path, seed, gazelle):
    state_step = step_by_name(jobs["pr-checks"], "Verify warm seed")
    result, _, summary = run_step(tmp_path, state_step, seed=seed, gazelle=gazelle)
    assert result.returncode == 1
    assert "::error" in result.stdout
    assert "Failing closed" in summary.read_text()


def test_single_required_job_without_continue_on_error(jobs):
    # Required pr-checks runs in a single homelab-bazel-fork job (one 15 GiB
    # restore per PR) with no continue-on-error and no skip-on-cold bypass.
    assert list(jobs) == ["pr-checks"]
    job = jobs["pr-checks"]
    assert job["name"] == "pr-checks"
    assert job["runs-on"] == "homelab-bazel-fork"
    assert not job.get("continue-on-error")
    assert "head.repo.full_name == github.repository" in job["if"]
    state_step, checks_step, upload_step = job["steps"]
    assert state_step["id"] == "state"
    assert checks_step["id"] == "checks"
    assert "if" not in checks_step
    assert not checks_step.get("continue-on-error")
    assert upload_step["uses"].startswith("actions/upload-artifact@")


@COLD
def test_checks_job_fails_on_a_cold_runner(jobs, tmp_path, seed, gazelle):
    checks_step = step_by_name(
        jobs["pr-checks"],
        "Run PR checks on warm gVisor-fork Bazel runner",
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
    for step in jobs["pr-checks"]["steps"]:
        if "run" not in step:
            continue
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
        jobs["pr-checks"],
        "Run PR checks on warm gVisor-fork Bazel runner",
    )
    run, warm = checks_step["run"], WARM.read_text()
    checks = [
        arg
        for arg in bazel_command(tmp_path, run, 'warm_bazel="', "t_test=")
        if not arg.startswith("--profile=")
    ]
    assert "test" in checks and "//projects/..." in checks
    assert checks == bazel_command(tmp_path, warm, "bazel_cmd=(", "|| warm_rc=")


def test_warm_and_pr_share_sanitized_bazel_client_env(jobs):
    """Both bazel-warm.sh and pr-checks.yml must invoke Bazel with identical
    `env -i` client env vars so Starlark repo rules stay cached across boot."""
    checks_run = step_by_name(
        jobs["pr-checks"],
        "Run PR checks on warm gVisor-fork Bazel runner",
    )["run"]
    warm = WARM.read_text()
    for token in (
        "env -i",
        '"HOME=${out_root}/.warm-home"',
        '"TMPDIR=${out_root}/.warm-tmp"',
        '"GOPATH=${out_root}/.warm-home/go"',
        '"GOCACHE=${out_root}/.warm-home/go-build"',
        '"USER=root"',
        '"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"',
        '"LANG=C.UTF-8"',
    ):
        assert token in warm, f"missing {token!r} in bazel-warm.sh"
        assert token in checks_run, f"missing {token!r} in pr-checks.yml"
    assert ".docker/config.json" not in checks_run


def test_warm_seed_ends_on_the_test_graph():
    """A build with other output flags after the test command drops the warm
    test graph from the snapshot."""
    warm = WARM.read_text()
    commands = re.findall(r'"\$\{bazel_cmd\[@\]\}" (\w+)', warm)
    assert commands == ["build", "test", "test", "info"]
    call = warm.index("if ! parity_tools_build")
    assert call < warm.index('"${bazel_cmd[@]}" test')


def test_required_workflow_includes_merge_group_and_non_docker_parity_gates(jobs):
    workflow = yaml.safe_load(WORKFLOW.read_text())
    on_block = workflow.get("on", workflow.get(True))
    assert "merge_group" in on_block
    assert workflow["permissions"] == {"contents": "read", "packages": "read"}
    assert "github.event_name == 'merge_group'" in jobs["pr-checks"]["if"]

    checks_run = step_by_name(
        jobs["pr-checks"],
        "Run PR checks on warm gVisor-fork Bazel runner",
    )["run"]
    for gate in (
        "pr_content_scan.py",
        "consumer_dns_inventory",
        "check-invariants",
        "test_source_reachability.py",
        "//bazel/tla:drift",
        "activation.go",
        "collector_optin_test",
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
    ):
        assert gate in checks_run, f"missing parity gate {gate!r} in pr-checks workflow"


def test_format_invariants_and_doc_links_run_from_prebuilt_binaries(jobs):
    """format_invariants and check_doc_links must run directly from materialized
    py_venv_binary outputs in parallel, with venv activation checks before
    skipping parity_tools_build."""
    checks_run = step_by_name(
        jobs["pr-checks"],
        "Run PR checks on warm gVisor-fork Bazel runner",
    )["run"]
    warm = WARM.read_text()
    for target in (
        "//bazel/tools/format/invariants:check_invariants",
        "//bazel/tools/format/doc_links:check_doc_links",
    ):
        assert target in warm, f"missing pre-warm target {target!r} in bazel-warm.sh"
        assert target in checks_run, f"missing build target {target!r} in pr-checks.yml"
    for token in (
        "./bazel-bin/bazel/tools/format/invariants/.check_invariants/bin/activate",
        "./bazel-bin/bazel/tools/format/doc_links/.check_doc_links/bin/activate",
        'spawn_parity_gate "format_invariants"',
        'spawn_parity_gate "check_doc_links"',
    ):
        assert token in checks_run, f"missing {token!r} in pr-checks.yml"


def test_shellcheck_bin_lookup_matches_exact_binary_name(jobs):
    """shellcheck_bin lookup must filter with -name shellcheck so find never
    picks sibling files like shellcheck.repo_mapping."""
    checks_run = step_by_name(
        jobs["pr-checks"],
        "Run PR checks on warm gVisor-fork Bazel runner",
    )["run"]
    lookups = [
        line.strip() for line in checks_run.splitlines() if "shellcheck_bin=" in line
    ]
    assert len(lookups) == 2, f"expected 2 shellcheck_bin lookups, got {lookups}"
    for line in lookups:
        assert "-name shellcheck" in line, f"missing -name shellcheck in {line!r}"
