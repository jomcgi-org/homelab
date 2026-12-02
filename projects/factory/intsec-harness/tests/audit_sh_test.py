"""audit.sh: the INTSEC-REASON line on a harness failure."""

from __future__ import annotations

import os
import subprocess
from pathlib import Path

AUDIT_SH = Path(os.path.abspath(__file__)).parent.parent / "audit.sh"


def _stub(path: Path, body: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text("#!/bin/sh\n" + body)
    path.chmod(0o755)


def _run(tmp_path: Path, stderr: str) -> subprocess.CompletedProcess:
    """Run audit.sh with a stub Go and a stub python3 that fails."""
    repo = tmp_path / "repo"
    repo.mkdir()
    (repo / "go.mod").write_text("module x\n\ngo 1.26.0\n")
    err = tmp_path / "stderr.txt"
    err.write_text(stderr)
    _stub(tmp_path / "py" / "python3", f"cat {err} >&2\nexit 1\n")
    _stub(
        tmp_path / "go" / "bin" / "go",
        'if [ "$1" = env ]; then echo go1.26.0; fi\nexit 0\n',
    )
    env = {
        "PATH": "/usr/bin:/bin",
        "HOME": str(tmp_path),
        "INTSEC_PYTHON_BIN": str(tmp_path / "py"),
        "INTSEC_GOROOT": str(tmp_path / "go"),
    }
    return subprocess.run(
        ["bash", str(AUDIT_SH), str(repo), "m", "projects/a", "-", "/dev/null"],
        env=env,
        capture_output=True,
        text=True,
        check=False,
    )


def test_reason_prefers_the_harness_error_line(tmp_path):
    long_line = "noise " * 200
    out = _run(
        tmp_path,
        "intsec-harness: run failed: find agent exited rc=1 without a result\n"
        "[intsec] progress\n"
        f"{long_line}\n"
        "intsec-weekly: pass projects failed (rc=1)\n",
    )
    assert out.returncode == 1
    assert out.stdout == (
        "INTSEC-REASON audit.sh: the harness exited 1: intsec-harness: run failed:"
        " find agent exited rc=1 without a result\n"
    )


def test_reason_keeps_the_end_of_a_long_error(tmp_path):
    # No harness line, as for a traceback: the end holds the cause.
    cause = "OSError: [Errno 7] Argument list too long"
    out = _run(tmp_path, "Traceback (most recent call last):\n" + "x" * 1000 + cause)
    line = out.stdout.strip()
    prefix = "INTSEC-REASON audit.sh: the harness exited 1: "
    assert out.returncode == 1 and "\n" not in line
    assert line.startswith(prefix) and line.endswith(cause)
    assert len(line) <= len(prefix) + 400
