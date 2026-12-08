#!/usr/bin/env python3
"""Exercise repo-root-sync.sh against temporary git repositories."""

import fcntl
import os
import subprocess
from pathlib import Path

SCRIPT = Path(__file__).with_name("repo-root-sync.sh").resolve()
SERVICE = Path(__file__).with_name("repo-root-sync.service").resolve()
TIMER = Path(__file__).with_name("repo-root-sync.timer").resolve()


def _git(repo: Path, *args: str) -> str:
    env = {
        **os.environ,
        "GIT_AUTHOR_NAME": "Test",
        "GIT_AUTHOR_EMAIL": "test@example.com",
        "GIT_COMMITTER_NAME": "Test",
        "GIT_COMMITTER_EMAIL": "test@example.com",
    }
    result = subprocess.run(
        ["git", "-C", str(repo), *args],
        env=env,
        capture_output=True,
        text=True,
        check=True,
        timeout=10,
    )
    return result.stdout.strip()


def _make_repos(tmp_path: Path) -> tuple[Path, Path, Path]:
    origin = tmp_path / "origin.git"
    origin.mkdir()
    _git(origin, "init", "--bare", "--initial-branch=main")

    seed = tmp_path / "seed"
    subprocess.run(
        ["git", "clone", str(origin), str(seed)],
        capture_output=True,
        text=True,
        check=True,
        timeout=10,
    )
    _git(seed, "checkout", "-B", "main")
    (seed / "file.txt").write_text("v1\n")
    _git(seed, "add", "file.txt")
    _git(seed, "commit", "-m", "initial")
    _git(seed, "push", "-u", "origin", "main")

    root = tmp_path / "root"
    subprocess.run(
        ["git", "clone", str(origin), str(root)],
        capture_output=True,
        text=True,
        check=True,
        timeout=10,
    )
    return origin, seed, root


def _push_upstream(seed: Path, content: str, message: str) -> str:
    (seed / "file.txt").write_text(content)
    _git(seed, "add", "file.txt")
    _git(seed, "commit", "-m", message)
    _git(seed, "push", "origin", "main")
    return _git(seed, "rev-parse", "HEAD")


def _run_sync(root: Path) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["bash", str(SCRIPT)],
        env={**os.environ, "REPO_ROOT": str(root)},
        capture_output=True,
        text=True,
        timeout=10,
    )


def test_fast_forwards_and_reports_up_to_date(tmp_path: Path) -> None:
    _, seed, root = _make_repos(tmp_path)
    new_head = _push_upstream(seed, "v2\n", "upstream advance")

    result = _run_sync(root)
    assert result.returncode == 0, result.stderr
    assert "fast-forwarded " in result.stdout
    assert _git(root, "rev-parse", "HEAD") == new_head

    again = _run_sync(root)
    assert again.returncode == 0, again.stderr
    assert "up to date at " in again.stdout


def test_untracked_file_does_not_block_sync(tmp_path: Path) -> None:
    _, seed, root = _make_repos(tmp_path)
    (root / "scratch.txt").write_text("keep me\n")
    new_head = _push_upstream(seed, "v2\n", "upstream advance")

    result = _run_sync(root)
    assert result.returncode == 0, result.stderr
    assert _git(root, "rev-parse", "HEAD") == new_head
    assert (root / "scratch.txt").read_text() == "keep me\n"


def test_skips_when_dirty_off_branch_detached_or_mid_operation(tmp_path: Path) -> None:
    _, seed, root = _make_repos(tmp_path)
    initial_head = _git(root, "rev-parse", "HEAD")
    _push_upstream(seed, "v2\n", "upstream advance")

    # Tracked change
    (root / "file.txt").write_text("dirty\n")
    dirty = _run_sync(root)
    assert dirty.returncode == 0
    assert "skip: root has tracked changes" in dirty.stdout
    assert _git(root, "rev-parse", "HEAD") == initial_head
    _git(root, "checkout", "--", "file.txt")

    # In-progress rebase/merge markers
    gitdir = Path(_git(root, "rev-parse", "--absolute-git-dir"))
    for marker in (
        "MERGE_HEAD",
        "CHERRY_PICK_HEAD",
        "REVERT_HEAD",
        "rebase-merge",
        "rebase-apply",
    ):
        marker_path = gitdir / marker
        marker_path.write_text("in-progress\n")
        mid = _run_sync(root)
        marker_path.unlink()
        assert mid.returncode == 0
        assert f"skip: {marker} present" in mid.stdout
        assert _git(root, "rev-parse", "HEAD") == initial_head

    # Off branch
    _git(root, "checkout", "-b", "feature")
    off = _run_sync(root)
    assert off.returncode == 0
    assert "skip: root is on 'feature', not main" in off.stdout

    # Detached HEAD
    _git(root, "checkout", "--detach", initial_head)
    detached = _run_sync(root)
    assert detached.returncode == 0
    assert "skip: root is on 'detached HEAD', not main" in detached.stdout


def test_diverged_main_exits_nonzero_without_modifying_head(tmp_path: Path) -> None:
    _, seed, root = _make_repos(tmp_path)
    _push_upstream(seed, "v2\n", "upstream advance")

    (root / "local.txt").write_text("local commit\n")
    _git(root, "add", "local.txt")
    _git(root, "commit", "-m", "local divergence")
    local_head = _git(root, "rev-parse", "HEAD")

    result = _run_sync(root)
    assert result.returncode == 1
    assert "cannot fast-forward" in result.stderr
    assert _git(root, "rev-parse", "HEAD") == local_head


def test_skips_when_lock_is_held(tmp_path: Path) -> None:
    _, seed, root = _make_repos(tmp_path)
    initial_head = _git(root, "rev-parse", "HEAD")
    _push_upstream(seed, "v2\n", "upstream advance")

    gitdir = Path(_git(root, "rev-parse", "--absolute-git-dir"))
    with (gitdir / "repo-root-sync.lock").open("w") as lock_file:
        fcntl.flock(lock_file.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
        result = _run_sync(root)
    assert result.returncode == 0
    assert "skip: another sync is running" in result.stdout
    assert _git(root, "rev-parse", "HEAD") == initial_head


def test_systemd_units_match_script_path_and_schedule() -> None:
    service_lines = SERVICE.read_text().splitlines()
    timer_lines = TIMER.read_text().splitlines()
    assert "Type=oneshot" in service_lines
    assert "Environment=REPO_ROOT=%h/repos/homelab" in service_lines
    assert "ExecStart=%h/.local/libexec/repo-root-sync.sh" in service_lines
    assert "OnUnitActiveSec=5min" in timer_lines
    assert "WantedBy=timers.target" in timer_lines
