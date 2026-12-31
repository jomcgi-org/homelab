"""Run the checks from the coder seed layers on a Linux amd64 test worker."""

from __future__ import annotations

import os
import subprocess
import tarfile
from pathlib import Path


def verify_offline_checks(
    root: Path, env: dict[str, str], python: Path, checks: list[Path]
) -> None:
    assert "/usr/bin" in env["PATH"].split(":")
    for layer in [python, *checks]:
        with tarfile.open(layer) as archive:
            archive.extractall(root, filter="data")

    # ci needs a checkout. Use pytest to check the YAML reader that ci lint uses.
    repo = root / "repo"
    subprocess.run(["git", "init", "-q", repo], check=True)
    (repo / "test_seed.py").write_text(
        "import yaml\n\ndef test_yaml():\n"
        "    assert yaml.safe_load('key: 1') == {'key': 1}\n"
    )
    commands = {
        "buildifier": ["--version"],
        "ci": ["--help"],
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
            env={"HOME": str(root), "PATH": f"{root}/usr/bin:/usr/bin:/bin"},
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
            timeout=30,
        )
        assert result.returncode == 0, f"{name}: {result.stdout}"
        assert result.stdout.strip(), name
