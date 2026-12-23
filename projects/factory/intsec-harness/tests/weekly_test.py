"""The weekly run: which passes run, the result line, and fail-closed exits."""

from __future__ import annotations

import hashlib
import json
import subprocess
from pathlib import Path

import pytest

from intsec_harness import weekly


def _git(repo: Path, *args: str) -> str:
    return subprocess.run(
        [
            "git",
            "-C",
            str(repo),
            "-c",
            "user.name=t",
            "-c",
            "user.email=t@example.invalid",
            *args,
        ],
        check=True,
        capture_output=True,
        text=True,
    ).stdout.strip()


def _commit(repo: Path, path: str, text: str) -> str:
    file = repo / path
    file.parent.mkdir(parents=True, exist_ok=True)
    file.write_text(text)
    _git(repo, "add", ".")
    _git(repo, "commit", "-q", "-m", f"change {path}")
    return _git(repo, "rev-parse", "HEAD")


@pytest.fixture
def repo(tmp_path: Path) -> Path:
    repo = tmp_path / "repo"
    repo.mkdir()
    _git(repo, "init", "-q", "-b", "main")
    _commit(repo, "README", "fixture\n")
    _commit(repo, "projects/a/a.go", "package a\n")
    _commit(repo, "bazel/b.bzl", "# b\n")
    return repo


class FakeCLI:
    """Stands in for cli.main: records each pass and returns set records."""

    def __init__(self, records=None, fail_on=None):
        self.calls: list[dict] = []
        self.records = records or {}
        self.fail_on = fail_on

    def __call__(self, argv, backend=None):
        args = dict(zip(argv[::2], argv[1::2]))
        known = Path(args["--known"]).read_text().split()
        self.calls.append(
            {
                "range": args["--range"],
                "subsystem": args["--subsystem"],
                "known": known,
                "max_files": args.get("--max-files"),
            }
        )
        if args["--subsystem"] == self.fail_on:
            return 1
        out = self.records.get(args["--subsystem"], [])
        Path(args["--out"]).write_text(json.dumps(out))
        return 0


def _record(fingerprint: str) -> dict:
    return {"fingerprint": fingerprint, "title": "t"}


def _result(capsys) -> dict:
    lines = capsys.readouterr().out.splitlines()
    assert len(lines) == 2 and lines[0].startswith(weekly.RESULT_PREFIX)
    line = lines[0].removeprefix(weekly.RESULT_PREFIX)
    assert lines[1] == weekly.check_line(line)
    return json.loads(line)


def test_diff_passes_cover_changed_roots_then_the_subsystem(repo, monkeypatch, capsys):
    base = _git(repo, "rev-parse", "HEAD~2")
    head = _git(repo, "rev-parse", "HEAD")
    root = _git(repo, "rev-list", "--max-parents=0", "HEAD")
    fake = FakeCLI(
        records={
            "projects": [_record("intsec:projects/a/a.go:injection")],
            "projects/a": [
                _record("intsec:projects/a/a.go:injection"),
                _record("intsec:projects/a/a.go:authz"),
            ],
        }
    )
    monkeypatch.setattr(weekly.cli, "main", fake)
    known = repo.parent / "known.txt"
    known.write_text("intsec:old:secrets\n")
    rc = weekly.main(
        [
            "--repo",
            str(repo),
            "--base",
            base,
            "--subsystem",
            "projects/a",
            "--diff-root",
            "projects",
            "--diff-root",
            "bazel",
            "--diff-root",
            "tools",
            "--known",
            str(known),
            "--no-skills",
        ]
    )
    assert rc == 0
    # tools is absent and unchanged: no pass for it.
    assert [(c["range"], c["subsystem"]) for c in fake.calls] == [
        (f"{base}..{head}", "projects"),
        (f"{base}..{head}", "bazel"),
        (f"{root}..{head}", "projects/a"),
    ]
    # A later pass skips what an earlier one verified.
    assert fake.calls[2]["known"] == [
        "intsec:old:secrets",
        "intsec:projects/a/a.go:injection",
    ]
    envelope = _result(capsys)
    assert envelope["version"] == 1
    assert (envelope["base"], envelope["head"]) == (base, head)
    assert envelope["subsystem"] == "projects/a"
    assert envelope["toolchain_ok"] is True and envelope["toolchain_problems"] == []
    assert [r["fingerprint"] for r in envelope["records"]] == [
        "intsec:projects/a/a.go:injection",
        "intsec:projects/a/a.go:authz",
    ]


def test_diff_passes_are_capped_and_count_skipped_files(repo, monkeypatch, capsys):
    base = _git(repo, "rev-parse", "HEAD")
    _commit(repo, "projects/a/b.go", "package a\n")
    _commit(repo, "projects/a/c.go", "package a\n")
    monkeypatch.setattr(weekly, "DIFF_MAX_FILES", 1)
    fake = FakeCLI()
    monkeypatch.setattr(weekly.cli, "main", fake)
    rc = weekly.main(
        [
            "--repo",
            str(repo),
            "--base",
            base,
            "--subsystem",
            "projects/a",
            "--diff-root",
            "projects",
        ]
    )
    assert rc == 0
    # The diff pass is capped; the subsystem pass reads the whole subsystem.
    assert [(c["subsystem"], c["max_files"]) for c in fake.calls] == [
        ("projects", "1"),
        ("projects/a", None),
    ]
    assert _result(capsys)["skipped_files"] == 1


def test_no_new_commits_runs_only_the_subsystem(repo, monkeypatch, capsys):
    head = _git(repo, "rev-parse", "HEAD")
    fake = FakeCLI()
    monkeypatch.setattr(weekly.cli, "main", fake)
    rc = weekly.main(
        ["--repo", str(repo), "--base", head, "--subsystem", "bazel"]
        + ["--diff-root", "projects"]
    )
    assert rc == 0
    assert [c["subsystem"] for c in fake.calls] == ["bazel"]
    assert _result(capsys)["records"] == []


def test_first_run_starts_a_week_back(repo, monkeypatch, capsys):
    # Every fixture commit is recent, so the window reaches the first commit.
    root = _git(repo, "rev-list", "--max-parents=0", "HEAD")
    monkeypatch.setattr(weekly.cli, "main", FakeCLI())
    assert weekly.main(["--repo", str(repo), "--subsystem", "bazel"]) == 0
    assert _result(capsys)["base"] == root


def test_a_failed_pass_prints_no_result(repo, monkeypatch, capsys):
    base = _git(repo, "rev-parse", "HEAD~1")
    monkeypatch.setattr(weekly.cli, "main", FakeCLI(fail_on="bazel"))
    rc = weekly.main(
        ["--repo", str(repo), "--base", base, "--subsystem", "projects/a"]
        + ["--diff-root", "bazel"]
    )
    assert rc == 1
    assert weekly.RESULT_PREFIX not in capsys.readouterr().out


def test_a_base_off_main_audits_nothing(repo, monkeypatch, capsys):
    _git(repo, "checkout", "-q", "-b", "side", "HEAD~1")
    side = _commit(repo, "other", "x\n")
    _git(repo, "checkout", "-q", "main")
    fake = FakeCLI()
    monkeypatch.setattr(weekly.cli, "main", fake)
    rc = weekly.main(["--repo", str(repo), "--base", side, "--subsystem", "bazel"])
    assert rc == 2
    assert fake.calls == []
    assert weekly.RESULT_PREFIX not in capsys.readouterr().out


def test_result_line_stays_under_the_budget_dropping_low_severity_first():
    big = "x" * 50_000
    records = [
        {
            "fingerprint": f"intsec:a{i}.go:-:authz",
            "severity": sev,
            "location": f"a{i}.go:1",
            "impact": big,
            "trace": [big, "short"],
            "verification": {"test_command": big},
        }
        for i, sev in enumerate(["low", "critical", "medium", "high"] * 10)
    ]
    line, dropped = weekly.result_line({"version": 1}, records)
    assert len(line) <= weekly.ENVELOPE_BUDGET
    envelope = json.loads(line)
    kept = envelope["records"]
    assert dropped == envelope["dropped"] == len(records) - len(kept) > 0
    order = [weekly._RANK[r["severity"]] for r in kept]
    assert order == sorted(order) and order[0] == 0
    # Free text is clipped; keys a caller checks are exact.
    assert len(kept[0]["impact"]) == weekly.FIELD_LIMIT + 3
    assert len(kept[0]["verification"]["test_command"]) == weekly.FIELD_LIMIT + 3
    assert kept[0]["fingerprint"].startswith("intsec:a")
    assert line.isascii() and "\n" not in line


def test_check_line_binds_the_exact_bytes():
    line, _ = weekly.result_line({"version": 1}, [])
    digest = hashlib.sha256(line.encode()).hexdigest()
    assert weekly.check_line(line) == f"INTSEC-CHECK sha256={digest} bytes={len(line)}"


def test_toolchain_problems_reach_the_envelope(repo, monkeypatch, capsys):
    head = _git(repo, "rev-parse", "HEAD")
    monkeypatch.setattr(weekly.cli, "main", FakeCLI())
    rc = weekly.main(
        ["--repo", str(repo), "--base", head, "--subsystem", "bazel"]
        + ["--toolchain-problem", "module-cache", "--toolchain-problem", "go-version"]
    )
    assert rc == 0
    envelope = _result(capsys)
    assert envelope["toolchain_ok"] is False
    assert envelope["toolchain_problems"] == ["go-version", "module-cache"]
    with pytest.raises(SystemExit):
        weekly.main(
            [
                "--repo",
                str(repo),
                "--subsystem",
                "x",
                "--toolchain-problem",
                "free text",
            ]
        )
