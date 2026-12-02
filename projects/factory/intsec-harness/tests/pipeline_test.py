"""End-to-end pipeline test with a deterministic fake agent backend.

The fake find agent always proposes the same two candidates. The fake grader
always says PASS and supplies the text of a reproducing test. The harness
writes that test into a fresh snapshot and runs it for real, so the planted
fixture gives two verified records and the clean fixture gives zero.
"""

from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
from pathlib import Path

import pytest

from intsec_harness import cli, pipeline

TESTDATA = Path(os.path.abspath(__file__)).parent.parent / "testdata"

GO_TEST = """\
package files

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadLeavesRoot(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "outside.txt"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Read(root, "../outside.txt")
	if err != nil || string(got) != "outside" {
		t.Fatalf("Read stayed inside root: %v", err)
	}
}
"""

PY_TEST = """\
import os
import sys
import tempfile

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from runner import greet

marker = os.path.join(tempfile.mkdtemp(), "marker")
greet("x; touch " + marker)
assert os.path.exists(marker), "the shell did not run the second command"
"""

CANDIDATES = [
    {
        "file": "svc/files/files.go",
        "line": 12,
        "function": "Read",
        "bug_class": "path-traversal",
        "title": "Read joins an unchecked name to root",
        "severity": "high",
        "confidence": "high",
        "component": "svc/files",
        "attacker_prerequisite": "caller controls name",
        "trace": ["svc/files/files.go:12 - name reaches os.ReadFile"],
        "impact": "reads files outside root",
        "config_evidence": "none",
        "reproduction": "call Read with a parent-directory name",
        "fix_idea": "reject names that are not local",
        "neutral_fix_title": "Check file names in svc/files",
        "assumptions": "none",
        "gaps": "none",
    },
    {
        "file": "svc/runner/runner.py",
        "line": 11,
        "bug_class": "injection",
        "title": "greet puts name into a shell command line",
        "severity": "high",
        "confidence": "high",
        "component": "svc/runner",
        "attacker_prerequisite": "caller controls name",
        "trace": ["svc/runner/runner.py:11 - name reaches the shell"],
        "impact": "runs commands",
        "config_evidence": "none",
        "reproduction": "call greet with a shell separator",
        "fix_idea": "pass an argument list",
        "neutral_fix_title": "Use argument lists in svc/runner",
        "assumptions": "none",
        "gaps": "none",
    },
    # Breaks the record contract (outside the subsystem): the harness drops it.
    {
        **dict.fromkeys(("title", "severity", "confidence"), "x"),
        "file": "README",
        "line": 1,
        "bug_class": "secrets",
    },
]

GRADES = {
    "svc/files/files.go": (
        "svc/files/files_intsec_test.go",
        GO_TEST,
        "go test -v -run '^TestReadLeavesRoot$' ./svc/files/"
        " | grep -- '--- PASS: TestReadLeavesRoot'",
    ),
    "svc/runner/runner.py": (
        "svc/runner/intsec_repro.py",
        PY_TEST,
        "python3 svc/runner/intsec_repro.py",
    ),
}


class FakeAgent:
    """Deterministic backend. Records each call for the assertions."""

    def __init__(self) -> None:
        self.calls: list[tuple[str, str]] = []

    def __call__(self, role: str, prompt: str, workdir: str, tag: str) -> str:
        self.calls.append((role, workdir))
        assert os.path.isdir(workdir)
        if role == "find":
            return f"<findings>{json.dumps(CANDIDATES)}</findings>\nDone."
        assert role == "grade"
        file = next(f for f in GRADES if f'"file": "{f}"' in prompt)
        path, content, command = GRADES[file]
        return (
            "<verdict>PASS</verdict>\n"
            f'<test_file path="{path}">\n{content}</test_file>\n'
            f"<test_command>{command}</test_command>\n"
            "<reproduction>the test calls the function with hostile input</reproduction>\n"
            "<evidence>3/3 runs exit 0</evidence>"
        )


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


def _fixture_repo(tmp_path: Path, name: str) -> Path:
    repo = tmp_path / name
    repo.mkdir()
    _git(repo, "init", "-q", "-b", "main")
    (repo / "README").write_text("synthetic fixture\n")
    (repo / "go.mod").write_text("module example.invalid/fixture\n\ngo 1.22\n")
    _git(repo, "add", ".")
    _git(repo, "commit", "-q", "-m", "base")
    shutil.copytree(TESTDATA / name, repo, dirs_exist_ok=True)
    _git(repo, "add", ".")
    _git(repo, "commit", "-q", "-m", "add svc")
    return repo


@pytest.fixture
def toolchain_path(tmp_path_factory, monkeypatch):
    """Put `go` and `python3` on PATH for the reproducing tests."""
    bin_dir = tmp_path_factory.mktemp("bin")
    go = os.environ.get("GO_BIN")
    if go:
        go = os.path.abspath(go)
        goroot = os.path.dirname(os.path.dirname(go))
        (bin_dir / "go").write_text(
            f'#!/bin/sh\nexport GOROOT="{goroot}"\nexec "{go}" "$@"\n'
        )
        (bin_dir / "go").chmod(0o755)
    elif not shutil.which("go"):
        pytest.skip("no Go toolchain: run under Bazel or put go on PATH")
    (bin_dir / "python3").write_text(f'#!/bin/sh\nexec "{sys.executable}" "$@"\n')
    (bin_dir / "python3").chmod(0o755)
    monkeypatch.setenv("PATH", f"{bin_dir}{os.pathsep}{os.environ['PATH']}")
    monkeypatch.setenv("CGO_ENABLED", "0")


def _run(repo: Path, tmp_path: Path) -> tuple[list[dict], FakeAgent]:
    agent = FakeAgent()
    out = tmp_path / "records.json"
    rc = cli.main(
        [
            "--repo",
            str(repo),
            "--range",
            "main~1..main",
            "--subsystem",
            "svc",
            "--out",
            str(out),
        ],
        backend=agent,
    )
    assert rc == 0
    return json.loads(out.read_text()), agent


@pytest.mark.usefixtures("toolchain_path")
def test_planted_fixture_gives_two_verified_records(tmp_path):
    repo = _fixture_repo(tmp_path, "planted")
    records, agent = _run(repo, tmp_path)

    assert sorted(r["fingerprint"] for r in records) == [
        "intsec:svc/files/files.go:Read:path-traversal",
        # No function given: the stable fallback.
        "intsec:svc/runner/runner.py:-:injection",
    ]
    for r in records:
        assert {"title", "severity", "location", "reproduction", "fix_idea"} <= r.keys()
        assert r["commit"] == _git(repo, "rev-parse", "main")
    # One find agent and one grader per valid candidate, each in its own snapshot
    # outside the repository.
    assert [role for role, _ in agent.calls] == ["find", "grade", "grade"]
    workdirs = [wd for _, wd in agent.calls]
    assert len(set(workdirs)) == 3
    assert not any(Path(wd).is_relative_to(repo) for wd in workdirs)
    # No reproduction code reaches the repository.
    assert _git(repo, "status", "--porcelain") == ""


@pytest.mark.usefixtures("toolchain_path")
def test_clean_fixture_gives_zero_records(tmp_path):
    repo = _fixture_repo(tmp_path, "clean")
    records, agent = _run(repo, tmp_path)
    # The fake grader still claims PASS. The real test runs fail, so nothing verifies.
    assert records == []
    assert [role for role, _ in agent.calls] == ["find", "grade", "grade"]


def test_range_without_subsystem_changes_runs_no_agent(tmp_path):
    repo = _fixture_repo(tmp_path, "planted")
    (repo / "README").write_text("changed\n")
    _git(repo, "commit", "-q", "-am", "docs")
    scope = pipeline.resolve_scope(str(repo), "main~1..main", "svc")
    agent = FakeAgent()
    assert pipeline.run(scope, agent) == []
    assert agent.calls == []


def test_grader_test_cannot_leave_the_snapshot(tmp_path):
    repo = _fixture_repo(tmp_path, "planted")
    scope = pipeline.resolve_scope(str(repo), "main~1..main", "svc")
    ok, why = pipeline.rerun_test(scope, "../escape.py", "", "true", str(tmp_path))
    assert not ok and "outside" in why
    ok, why = pipeline.rerun_test(
        scope, "svc/runner/runner.py", "", "true", str(tmp_path)
    )
    assert not ok and "overwrites" in why


def test_pure_renames_are_not_listed_and_the_cap_counts_the_rest(tmp_path):
    repo = tmp_path / "r"
    repo.mkdir()
    _git(repo, "init", "-q", "-b", "main")
    body = "".join(f"line {i} of a file long enough to compare\n" for i in range(40))
    for name in ("moved", "edited", "kept"):
        (repo / "svc").mkdir(exist_ok=True)
        (repo / "svc" / f"{name}.go").write_text(f"// {name}\n" + body)
    _git(repo, "add", ".")
    _git(repo, "commit", "-q", "-m", "base")
    (repo / "svc" / "new").mkdir()
    _git(repo, "mv", "svc/moved.go", "svc/new/moved.go")
    _git(repo, "mv", "svc/edited.go", "svc/new/edited.go")
    with open(repo / "svc" / "new" / "edited.go", "a") as f:
        f.write("// one edit\n")
    with open(repo / "svc" / "kept.go", "a") as f:
        f.write("// one edit\n")
    (repo / "svc" / "added.go").write_text("package svc\n")
    _git(repo, "add", "-A")
    _git(repo, "commit", "-q", "-m", "move")
    scope = pipeline.resolve_scope(str(repo), "main~1..main", "svc")
    # The pure rename changes no content; the edited rename lists its new path.
    assert sorted(scope.changed_files) == [
        "svc/added.go",
        "svc/kept.go",
        "svc/new/edited.go",
    ]
    assert scope.skipped_files == 0
    capped = pipeline.resolve_scope(str(repo), "main~1..main", "svc", max_files=2)
    assert capped.changed_files == scope.changed_files[:2]
    assert capped.skipped_files == 1


def test_bad_scope_is_rejected(tmp_path):
    repo = _fixture_repo(tmp_path, "planted")
    for bad_range, sub in [
        ("main", "svc"),
        ("main~1...main", "svc"),
        ("main~1..main", "../x"),
    ]:
        with pytest.raises(ValueError):
            pipeline.resolve_scope(str(repo), bad_range, sub)


def _assistant(text: str) -> dict:
    return {
        "type": "assistant",
        "message": {"content": [{"type": "text", "text": text}]},
    }


OK_RESULT = {"type": "result", "subtype": "success", "is_error": False}


def _fake_claude(
    tmp_path: Path, lines: list[dict], rc: int = 0, stderr: str = ""
) -> Path:
    """A fake `claude` that records argv, env and stdin, then prints a stream."""
    fake = tmp_path / "claude"
    stream = "\n".join(json.dumps(m) for m in lines)
    fake.write_text(
        "#!/bin/sh\n"
        f"printf '%s\\n' \"$@\" > {tmp_path}/argv\n"
        f"env > {tmp_path}/env\n"
        f"cat > {tmp_path}/stdin\n"
        f"printf '%s\\n' '{stderr}' >&2\n"
        f"cat <<'EOF'\n{stream}\nEOF\n"
        f"exit {rc}\n"
    )
    fake.chmod(0o755)
    return fake


def _cli(tmp_path: Path, fake: Path):
    from intsec_harness.agent import ClaudeCLI

    return ClaudeCLI(
        "claude-mythos-5-2",
        system_prompt="sys",
        plugin_dirs=["/skills/a"],
        transcript_dir=str(tmp_path / "t"),
        claude_bin=str(fake),
    )


def test_claude_cli_backend_returns_the_tagged_message(tmp_path, monkeypatch):
    monkeypatch.setenv("ANTHROPIC_BASE_URL", "http://broker.invalid")
    monkeypatch.setenv("INTSEC_TEST_SECRET", "do-not-pass")
    lines = [
        {"type": "system", "subtype": "init", "session_id": "s"},
        _assistant("<verdict>PASS</verdict>"),
        _assistant("Done."),
        OK_RESULT,
    ]
    backend = _cli(tmp_path, _fake_claude(tmp_path, lines))
    text = backend("grade", "the prompt", str(tmp_path), "verdict")
    assert text == "<verdict>PASS</verdict>"
    argv = (tmp_path / "argv").read_text().splitlines()
    assert argv[argv.index("--model") + 1] == "claude-mythos-5-2"
    assert argv[argv.index("--plugin-dir") + 1] == "/skills/a"
    # The prompt goes on stdin, so its size has no argv limit.
    assert "the prompt" not in argv
    assert (tmp_path / "stdin").read_text() == "the prompt"
    assert len(list((tmp_path / "t").iterdir())) == 1
    # The agent gets only the allowlisted environment.
    env = (tmp_path / "env").read_text()
    assert "ANTHROPIC_BASE_URL=http://broker.invalid" in env
    assert "INTSEC_TEST_SECRET" not in env


@pytest.mark.parametrize(
    ("lines", "rc", "why"),
    [
        ([_assistant("<verdict>PASS</verdict>")], 0, "without a result"),
        (
            [{"type": "result", "subtype": "error_max_turns", "is_error": True}],
            0,
            "failed",
        ),
        ([_assistant("<verdict>PASS</verdict>")], 3, "rc=3"),
    ],
)
def test_claude_cli_backend_raises_on_a_failed_run(tmp_path, lines, rc, why):
    from intsec_harness.agent import AgentError

    backend = _cli(tmp_path, _fake_claude(tmp_path, lines, rc, stderr="boom here"))
    # The error quotes the agent's stderr, so audit.sh can report the cause.
    with pytest.raises(AgentError, match=f"{why}.*boom here"):
        backend("grade", "p", str(tmp_path), "verdict")


def test_sandboxed_agents_get_is_sandbox(tmp_path, monkeypatch):
    # Substrate runs the sandbox as root; Claude Code refuses
    # bypassPermissions as root without IS_SANDBOX=1.
    monkeypatch.setenv("INTSEC_SANDBOX", "1")
    monkeypatch.delenv("IS_SANDBOX", raising=False)
    backend = _cli(tmp_path, _fake_claude(tmp_path, [_assistant("x"), OK_RESULT]))
    backend("grade", "p", str(tmp_path), "verdict")
    env = (tmp_path / "env").read_text().splitlines()
    assert "IS_SANDBOX=1" in env
    argv = (tmp_path / "argv").read_text().splitlines()
    assert argv[argv.index("--permission-mode") + 1] == "bypassPermissions"


def test_unsandboxed_agents_do_not_get_is_sandbox(tmp_path, monkeypatch):
    monkeypatch.delenv("INTSEC_SANDBOX", raising=False)
    monkeypatch.setenv("IS_SANDBOX", "1")
    backend = _cli(tmp_path, _fake_claude(tmp_path, [_assistant("x"), OK_RESULT]))
    backend("grade", "p", str(tmp_path), "verdict")
    assert "IS_SANDBOX" not in (tmp_path / "env").read_text()


@pytest.mark.parametrize(
    "find_text",
    [
        "Done, nothing to report.",
        "<findings>not json</findings>",
        '<findings>{"a": 1}</findings>',
    ],
)
def test_failed_find_exits_non_zero_and_writes_nothing(tmp_path, capsys, find_text):
    repo = _fixture_repo(tmp_path, "planted")
    out = tmp_path / "records.json"
    rc = cli.main(
        [
            "--repo",
            str(repo),
            "--range",
            "main~1..main",
            "--subsystem",
            "svc",
            "--out",
            str(out),
        ],
        backend=lambda role, prompt, workdir, tag: find_text,
    )
    assert rc == 1
    assert not out.exists()
    assert "[]" not in capsys.readouterr().out


def test_grader_without_verdict_fails_the_run(tmp_path):
    repo = _fixture_repo(tmp_path, "planted")

    def backend(role, prompt, workdir, tag):
        if role == "find":
            return f"<findings>{json.dumps(CANDIDATES[:1])}</findings>"
        return "I ran out of turns."

    rc = cli.main(
        ["--repo", str(repo), "--range", "main~1..main", "--subsystem", "svc"],
        backend=backend,
    )
    assert rc == 1


def test_negative_control_rejects_a_test_that_always_passes(tmp_path):
    repo = _fixture_repo(tmp_path, "planted")
    scope = pipeline.resolve_scope(str(repo), "main~1..main", "svc")
    ok, why = pipeline.rerun_test(
        scope, "svc/noop_test.sh", "exit 0\n", "true", str(tmp_path)
    )
    assert not ok and "without the test file" in why
    ok, _ = pipeline.rerun_test(
        scope, "svc/noop_test.sh", "exit 0\n", "sh svc/noop_test.sh", str(tmp_path)
    )
    assert ok


def test_rerun_timeout_kills_the_process_group(tmp_path, monkeypatch):
    repo = _fixture_repo(tmp_path, "planted")
    scope = pipeline.resolve_scope(str(repo), "main~1..main", "svc")
    monkeypatch.setattr(pipeline, "TEST_TIMEOUT_S", 1)
    marker = tmp_path / "survived"
    # The background child keeps the output pipe open. Without the group kill,
    # communicate() would wait for it.
    command = f"(sleep 3; touch {marker}) & sleep 30"
    ok, why = pipeline.rerun_test(scope, "svc/t.sh", "", command, str(tmp_path))
    assert not ok and "timed out" in why
    import time

    time.sleep(3.5)
    assert not marker.exists()


@pytest.mark.parametrize(
    ("value", "mode"), [("1", "bypassPermissions"), ("true", "auto"), ("", "auto")]
)
def test_bypass_only_for_sandbox_value_1(monkeypatch, value, mode):
    from intsec_harness.agent import permission_mode

    monkeypatch.setenv("INTSEC_SANDBOX", value)
    assert permission_mode() == mode


def test_dirty_skills_cache_is_fetched_again(tmp_path, monkeypatch):
    from intsec_harness import skills

    upstream = tmp_path / "upstream"
    upstream.mkdir()
    _git(upstream, "init", "-q")
    (upstream / "f").write_text("pinned\n")
    _git(upstream, "add", ".")
    _git(upstream, "commit", "-q", "-m", "pin")
    commit = _git(upstream, "rev-parse", "HEAD")
    monkeypatch.setattr(skills, "SKILLS_URL", str(upstream))
    dest = tmp_path / "cache"
    skills.fetch(str(dest), commit)
    (dest / "f").write_text("tampered\n")
    (dest / "extra").write_text("planted\n")
    skills.fetch(str(dest), commit)
    assert (dest / "f").read_text() == "pinned\n"
    assert not (dest / "extra").exists()


def test_function_part_is_stable():
    # One function, named three ways, keeps one key.
    for raw in ("Server.Serve", "(*Server).Serve", "Serve", " Serve() "):
        assert pipeline.function_part(raw) == "Serve"
        assert pipeline.fingerprint("a.go", raw, "authz") == "intsec:a.go:Serve:authz"
    assert pipeline.function_part("Client.Do") == "Do"
    for raw in (None, "", "-", "top level", "a/b", "x" * 200, "f(x)", "pkg.(x)"):
        assert pipeline.function_part(raw) == pipeline.NO_FUNCTION
    assert pipeline.fingerprint("a.go", None, "authz") == "intsec:a.go:-:authz"
