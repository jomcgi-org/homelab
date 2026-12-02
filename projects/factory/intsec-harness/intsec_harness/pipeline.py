# Copyright 2026 Anthropic PBC
# SPDX-License-Identifier: Apache-2.0
# Modified for the homelab repository: a reproducing test replaces the ASAN
# detector, and the scope is a git range plus one subsystem.
"""Find and verify.

    scope ──► find agent ──► candidates ──► grader agent ──► harness re-run ──► record
    (git)     (snapshot A)    (validated)    (snapshot B)     (snapshot C)

Each agent works in its own snapshot of the head commit, made with
`git archive`, so no agent writes to the repository. Only the grader's test
text crosses from snapshot B to snapshot C. A candidate becomes a record only
when the grader says PASS and the harness run of that test in the pristine
snapshot C exits 0.
"""

from __future__ import annotations

import io
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import tarfile
import tempfile
from dataclasses import dataclass, field
from pathlib import Path, PurePosixPath

from . import prompts
from .agent import AgentError, Backend, parse_test_file, parse_xml_tag

TEST_TIMEOUT_S = 600
_ENV_KEEP = {
    "PATH",
    "LANG",
    "LC_ALL",
    "TZ",
    "CGO_ENABLED",
    "GOROOT",
    "GOPATH",
    "GOMODCACHE",
    "GOFLAGS",
}
_RECORD_FIELDS = (
    "title",
    "severity",
    "confidence",
    "component",
    "attacker_prerequisite",
    "trace",
    "impact",
    "config_evidence",
    "reproduction",
    "fix_idea",
    "neutral_fix_title",
    "assumptions",
    "gaps",
)


def log(msg: str) -> None:
    print(f"[intsec] {msg}", file=sys.stderr, flush=True)


def _git(repo: str, *args: str) -> str:
    return subprocess.run(
        ["git", "-C", repo, *args], check=True, capture_output=True, text=True
    ).stdout


@dataclass
class Scope:
    repo: str
    base: str
    head: str
    subsystem: str
    changed_files: list[str] = field(default_factory=list)
    # Changed files over max_files that the find agent does not see.
    skipped_files: int = 0


# Rename detection stops above git's default limit and then lists a moved
# file as added. A layout move renames thousands of files at once.
RENAME_LIMIT = 10_000


def changed_files(repo: str, base: str, head: str, path: str) -> list[str]:
    """The files under ``path`` that ``base..head`` adds or edits.

    A pure rename (similarity 100%) changes no content, so it is left out.
    A rename or copy with edits lists its new path.
    """
    out = _git(
        repo,
        "diff",
        "--name-status",
        "-z",
        "-M",
        f"-l{RENAME_LIMIT}",
        "--diff-filter=d",
        base,
        head,
        "--",
        path,
    )
    fields = out.split("\0")
    files = []
    i = 0
    while i < len(fields) - 1:
        status = fields[i]
        if status[:1] in ("R", "C"):
            new = fields[i + 2]
            i += 3
            if status == "R100":
                continue
        else:
            new = fields[i + 1]
            i += 2
        files.append(new)
    return files


def resolve_scope(
    repo: str, git_range: str, subsystem: str, max_files: int = 0
) -> Scope:
    """Resolve ``BASE..HEAD`` and list the changed files under ``subsystem``.

    With ``max_files`` set, the list keeps the first ``max_files`` paths in
    path order and counts the rest as skipped: a 400-turn find agent cannot
    read thousands of files.
    """
    if "..." in git_range or git_range.count("..") != 1:
        raise ValueError(f"range must be BASE..HEAD, got {git_range!r}")
    base_ref, head_ref = git_range.split("..")
    sub = PurePosixPath(subsystem.strip("/"))
    if sub.is_absolute() or ".." in sub.parts or not sub.parts:
        raise ValueError(f"subsystem must be a repo-relative path, got {subsystem!r}")
    base = _git(repo, "rev-parse", "--verify", f"{base_ref}^{{commit}}").strip()
    head = _git(repo, "rev-parse", "--verify", f"{head_ref}^{{commit}}").strip()
    subprocess.run(
        ["git", "-C", repo, "cat-file", "-e", f"{head}:{sub}"],
        check=True,
        capture_output=True,
    )
    changed = changed_files(repo, base, head, str(sub))
    skipped = 0
    if max_files > 0 and len(changed) > max_files:
        skipped = len(changed) - max_files
        changed = changed[:max_files]
    return Scope(repo, base, head, str(sub), changed, skipped)


def snapshot(repo: str, commit: str, dest: str) -> str:
    """Extract ``commit`` into ``dest`` with git archive. Returns ``dest``."""
    data = subprocess.run(
        ["git", "-C", repo, "archive", "--format=tar", commit],
        check=True,
        capture_output=True,
    ).stdout
    with tarfile.open(fileobj=io.BytesIO(data)) as tar:
        tar.extractall(dest, filter="data")
    return dest


# The function part of the fingerprint: one plain identifier.
_FUNCTION = re.compile(r"[A-Za-z_][A-Za-z0-9_]{0,127}")
NO_FUNCTION = "-"


def function_part(raw: object) -> str:
    """The enclosing function's bare name, or ``-``.

    Agents name one function in several ways, so only the last dotted part
    counts: ``Server.Serve``, ``(*Server).Serve`` and ``Serve()`` all give
    ``Serve``, and a re-audit keeps the same key. ``-`` covers top-level
    code, non-code files and any other name.
    """
    name = str(raw or "").strip().removesuffix("()").rsplit(".", 1)[-1]
    return name if _FUNCTION.fullmatch(name) else NO_FUNCTION


def fingerprint(file: str, function: object, bug_class: str) -> str:
    """The dedupe key of a finding: intsec:<file>:<function>:<bug-class>.

    This is the only place that sets its format; it normalises the function
    part. The audit job (connector/intsecaudit) treats it as an opaque token.
    """
    return f"intsec:{file}:{function_part(function)}:{bug_class}"


def _validate(raw: dict, scope: Scope) -> dict | None:
    """A normalised candidate, or None if it breaks the record contract."""
    try:
        file = str(PurePosixPath(str(raw["file"]).removeprefix("./")))
        line = int(raw["line"])
        cls = raw["bug_class"]
    except (KeyError, TypeError, ValueError):
        return None
    inside = file == scope.subsystem or file.startswith(scope.subsystem + "/")
    if (
        not inside
        or ".." in PurePosixPath(file).parts
        or cls not in prompts.BUG_CLASSES
        or raw.get("severity") not in prompts.SEVERITIES
        or raw.get("confidence") not in prompts.CONFIDENCES
        or not raw.get("title")
    ):
        return None
    cand = {k: raw.get(k, "") for k in _RECORD_FIELDS}
    cand.update(file=file, line=line, bug_class=cls)
    cand["function"] = function_part(raw.get("function"))
    cand["fingerprint"] = fingerprint(file, cand["function"], cls)
    return cand


def parse_candidates(text: str, scope: Scope) -> list[dict]:
    block = parse_xml_tag(text, "findings")
    if block is None:
        raise AgentError("find agent emitted no <findings> tag")
    try:
        items = json.loads(block)
    except json.JSONDecodeError as e:
        raise AgentError(f"find agent emitted bad JSON: {e}") from e
    if not isinstance(items, list):
        raise AgentError("find agent <findings> is not a JSON array")
    out = []
    for raw in items:
        cand = _validate(raw, scope) if isinstance(raw, dict) else None
        if cand is None:
            log("dropped a candidate that breaks the record contract")
            continue
        out.append(cand)
    return out


def _test_env(home: str) -> dict[str, str]:
    env = {k: v for k, v in os.environ.items() if k in _ENV_KEEP}
    env.update(
        HOME=home,
        TMPDIR=home,
        GOCACHE=os.path.join(home, "gocache"),
        GOTOOLCHAIN="local",
        GOPROXY="off",
        PYTHONDONTWRITEBYTECODE="1",
    )
    return env


def _run(command: str, cwd: str, env: dict[str, str]) -> tuple[int | None, str]:
    """Run ``command`` in its own process group. rc is None on a timeout."""
    proc = subprocess.Popen(
        ["bash", "-c", command],
        cwd=cwd,
        env=env,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        start_new_session=True,
    )
    try:
        out, _ = proc.communicate(timeout=TEST_TIMEOUT_S)
    except subprocess.TimeoutExpired:
        os.killpg(proc.pid, signal.SIGKILL)
        out, _ = proc.communicate()
        return None, out[-4000:]
    return proc.returncode, out[-4000:]


def rerun_test(
    scope: Scope, test_path: str, content: str, command: str, work: str
) -> tuple[bool, str]:
    """Run the grader's test in pristine snapshots. Returns (passed, output).

    The test must exit 0 with the test file present, and the same command
    must fail without it. The second run is the negative control: it stops a
    command such as `true` from passing.
    """
    rel = PurePosixPath(test_path)
    if rel.is_absolute() or ".." in rel.parts or not rel.parts:
        return False, f"test path {test_path!r} is outside the snapshot"
    for with_test in (True, False):
        snap = snapshot(
            scope.repo, scope.head, tempfile.mkdtemp(dir=work, prefix="rerun-")
        )
        home = tempfile.mkdtemp(dir=work, prefix="home-")
        try:
            target = Path(snap, *rel.parts)
            if target.exists():
                return (
                    False,
                    f"test path {test_path!r} overwrites a file at {scope.head}",
                )
            if with_test:
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(content)
            rc, output = _run(command, snap, _test_env(home))
        finally:
            shutil.rmtree(snap, ignore_errors=True)
            shutil.rmtree(home, ignore_errors=True)
        if rc is None:
            return False, f"test timed out after {TEST_TIMEOUT_S}s"
        if with_test and rc != 0:
            return False, output
        if not with_test and rc == 0:
            return False, "the command passes without the test file"
    return True, output


def verify(cand: dict, scope: Scope, backend: Backend, work: str) -> dict | None:
    """Grade one candidate. Returns the record, or None if it does not verify."""
    snap = snapshot(scope.repo, scope.head, tempfile.mkdtemp(dir=work, prefix="grade-"))
    try:
        prompt = prompts.build_grade_prompt(
            head=scope.head, candidate_json=json.dumps(cand, indent=2)
        )
        text = backend("grade", prompt, snap, "verdict")
    finally:
        shutil.rmtree(snap, ignore_errors=True)
    verdict = parse_xml_tag(text, "verdict")
    if verdict is None:
        raise AgentError(f"{cand['fingerprint']}: grader emitted no <verdict> tag")
    verdict = verdict.upper()
    test = parse_test_file(text)
    command = parse_xml_tag(text, "test_command")
    if not verdict.startswith("PASS") or not test or not command:
        log(f"{cand['fingerprint']}: grader did not pass it")
        return None
    passed, output = rerun_test(scope, test[0], test[1], command, work)
    if not passed:
        log(f"{cand['fingerprint']}: reproducing test did not verify")
        log(output[-1000:])
        return None
    log(f"{cand['fingerprint']}: verified")
    return {
        "fingerprint": cand["fingerprint"],
        **{k: cand[k] for k in _RECORD_FIELDS},
        "reproduction": parse_xml_tag(text, "reproduction") or cand["reproduction"],
        "bug_class": cand["bug_class"],
        "function": cand["function"],
        "location": f"{cand['file']}:{cand['line']}",
        "commit": scope.head,
        "range": f"{scope.base}..{scope.head}",
        "subsystem": scope.subsystem,
        "verification": {
            "test_command": command,
            "grader_evidence": parse_xml_tag(text, "evidence") or "",
        },
    }


def run(
    scope: Scope,
    backend: Backend,
    *,
    find_runs: int = 1,
    mandoline: bool | None = None,
    known_fingerprints: list[str] | None = None,
) -> list[dict]:
    """The whole pipeline for one scope. Returns the verified records."""
    if not scope.changed_files:
        log(f"no changed files under {scope.subsystem} in the range")
        return []
    if mandoline is None:
        mandoline = shutil.which("mandoline") is not None
    known = set(known_fingerprints or [])
    work = tempfile.mkdtemp(prefix="intsec-")
    try:
        candidates: dict[str, dict] = {}
        for i in range(find_runs):
            snap = snapshot(scope.repo, scope.head, os.path.join(work, f"find-{i}"))
            prompt = prompts.build_find_prompt(
                base=scope.base,
                head=scope.head,
                subsystem=scope.subsystem,
                changed_files=scope.changed_files,
                mandoline=mandoline,
                known_fingerprints=sorted(known),
            )
            text = backend("find", prompt, snap, "findings")
            shutil.rmtree(snap, ignore_errors=True)
            for cand in parse_candidates(text, scope):
                if cand["fingerprint"] not in known:
                    candidates.setdefault(cand["fingerprint"], cand)
        log(f"{len(candidates)} candidate(s) to verify")
        records = []
        for cand in candidates.values():
            record = verify(cand, scope, backend, work)
            if record:
                records.append(record)
        return records
    finally:
        shutil.rmtree(work, ignore_errors=True)
