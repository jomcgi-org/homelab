"""Run the checks from the coder seed layers on a Linux amd64 test worker."""

from __future__ import annotations

import os
import subprocess
import sys
import tarfile
from pathlib import Path


def _commit_lint_input(repo: Path) -> Path:
    def git(*args: str) -> None:
        subprocess.run(["git", *args], cwd=repo, check=True)

    # Match turn-agent's detached checkout with only refs/factory/base.
    git("init", "-q")
    git("config", "user.name", "Fixture")
    git("config", "user.email", "fixture@example.test")
    git("symbolic-ref", "HEAD", "refs/factory/base")
    # The checkout supplies these unrelated checks before ci runs formatters.
    for path in ("invariants/check_invariants.py", "document_bundles/check_bundles.py"):
        checker = repo / "bazel/tools/format" / path
        checker.parent.mkdir(parents=True)
        checker.touch()
    git("add", ".")
    git("commit", "-qm", "base")
    git("checkout", "-q", "--detach")
    source = repo / "change.go"
    source.write_text("package sample\n\nvar answer=42\n")
    git("add", source.name)
    git("commit", "-qm", "change")
    return source


def verify_offline_checks(
    root: Path, env: dict[str, str], python: Path, checks: list[Path]
) -> None:
    assert "/usr/bin" in env["PATH"].split(":")
    assert env["CI_BASE_REF"] == "refs/factory/base"
    for layer in [python, *checks]:
        with tarfile.open(layer) as archive:
            archive.extractall(root, filter="data")

    # Only the empty checkout checks use the worker's Python. The pytest
    # launcher runs the seed's interpreter and YAML reader.
    (root / "python3").symlink_to(sys.executable)
    repo = root / "repo"
    repo.mkdir()
    (repo / "test_seed.py").write_text(
        "import yaml\n\ndef test_yaml():\n"
        "    assert yaml.safe_load('key: 1') == {'key': 1}\n"
    )
    source = _commit_lint_input(repo)
    commands = {
        "buildifier": ["--version"],
        "ci": ["lint"],
        "gofumpt": ["--version"],
        "helm": ["version", "--short"],
        "node": ["--version"],
        "prettier": ["--version"],
        "pytest": ["-q", "test_seed.py"],
        "ruff": ["--version"],
        "shellcheck": ["--version"],
        "shfmt": ["--version"],
    }
    for name, args in commands.items():
        binary = root / "usr/bin" / name
        assert binary.is_file() and os.access(binary, os.X_OK), name
        result = subprocess.run(
            [binary, *args],
            cwd=repo,
            env={
                "CI_BASE_REF": env["CI_BASE_REF"],
                "HOME": str(root),
                "PATH": f"{root}/usr/bin:{root}:/usr/bin:/bin",
            },
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
            timeout=30,
        )
        assert result.returncode == 0, f"{name}: {result.stdout}"
        assert result.stdout.strip(), name
        if name == "ci":
            expected = "package sample\n\nvar answer = 42\n"
            assert source.read_text() == expected, result.stdout
