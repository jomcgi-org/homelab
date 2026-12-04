"""Tests for the Mandoline telemetry digest."""

from __future__ import annotations

import json
import subprocess
import sys
from pathlib import Path

_SCRIPT = Path(__file__).with_name("digest.py")


def _line(**fields: object) -> str:
    base = {
        "ts": "2026-12-03T20:00:00Z",
        "mandoline_version": "0.27.1",
        "actor_role": "coder",
        "mode": "rw",
        "subcommand": "find",
        "flag_names": ["--json"],
        "target_ext": "none",
        "exit_code": 0,
        "error_class": "ok",
        "duration_ms": 10,
        "stdout_bytes": 100,
        "stderr_bytes": 0,
        "empty_result": False,
    }
    base.update(fields)
    return json.dumps(base)


def _run(tmp_path: Path, lines: list[str], *flags: str) -> str:
    log = tmp_path / "t.jsonl"
    log.write_text("\n".join(lines) + "\n")
    return subprocess.run(
        [sys.executable, str(_SCRIPT), *flags, str(log)],
        capture_output=True,
        text=True,
        check=True,
    ).stdout


def test_summarizes_usage_gaps_and_invented_commands(tmp_path: Path) -> None:
    lines = [
        _line(duration_ms=10),
        _line(duration_ms=30, mandoline_version="0.25.0"),
        _line(
            subcommand="slice",
            target_ext=".rs",
            error_class="empty_result",
            empty_result=True,
        ),
        _line(subcommand="slice", target_ext=".rs"),
        _line(
            subcommand="unknown",
            raw_cmd_token="expolre",
            error_class="unknown_cmd",
            exit_code=2,
        ),
        _line(
            flag_names=["--depht", "--json"], error_class="unknown_flag", exit_code=2
        ),
        "not json",
    ]
    summary = json.loads(_run(tmp_path, lines, "--json"))
    assert summary["records"] == 6
    assert summary["skipped_lines"] == 1
    finds = {(u["version"], u["subcommand"]): u["calls"] for u in summary["usage"]}
    assert finds[("0.27.1", "find")] == 2
    assert finds[("0.25.0", "find")] == 1
    assert summary["empty_hot_spots"] == [
        {
            "subcommand": "slice",
            "target_ext": ".rs",
            "empty": 1,
            "calls": 2,
            "empty_rate": 0.5,
        }
    ]
    assert summary["unknown_commands"] == {"expolre": 1}
    assert summary["flags_on_unknown_flag_calls"] == {"--depht": 1, "--json": 1}


def test_renders_markdown(tmp_path: Path) -> None:
    out = _run(tmp_path, [_line()])
    assert out.startswith("# Mandoline telemetry: 1 calls")
    assert "| 0.27.1 | coder | find | 1 |" in out
    assert "## Empty results\n\n- none" in out
