"""One run of the weekly INTSEC audit binding (HOME-235).

A run has two kinds of pass, each one harness run:

- the diff passes: main's commits since the last audited commit, once for
  each root in ``--diff-root`` that the range changed;
- the subsystem pass: the whole ``--subsystem``, as the range from the
  repository's first commit to the head.

A failed pass fails the run, and the run then prints no result. A good run
prints two lines: ``INTSEC-RESULT`` and the JSON envelope, then
``INTSEC-CHECK`` with the envelope's sha256 and length. The connector's
``intsec-audit`` job reads both from the session's final message and rejects
a copy that does not match.

    python -m intsec_harness.weekly --repo repo --subsystem projects/factory/broker \\
        --diff-root projects --base 0123abc... --model claude-mythos-5-2 --no-skills
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import subprocess
import sys
import tempfile
from collections.abc import Sequence

from . import cli, pipeline
from .agent import Backend

RESULT_PREFIX = "INTSEC-RESULT "
CHECK_PREFIX = "INTSEC-CHECK "
ENVELOPE_VERSION = 1
# The session copies the result line into its final message, and Claude
# Code cuts Bash output at BASH_MAX_OUTPUT_LENGTH (the chart sets it above
# this). The envelope stays under the budget: each free-text field is
# clipped, and the lowest-severity records are dropped first and counted.
ENVELOPE_BUDGET = 20_000
FIELD_LIMIT = 1_200
# Fields the job checks or keys on; never clipped.
_EXACT = {
    "fingerprint",
    "severity",
    "confidence",
    "bug_class",
    "function",
    "location",
    "commit",
    "range",
    "subsystem",
}
_RANK = {"critical": 0, "high": 1, "medium": 2, "low": 3}
# What audit.sh found wrong with the image's tools. The job prints each as
# fixed text, so a stale image never reads as a clean run.
TOOLCHAIN_PROBLEMS = ("go-version", "module-cache")
# The diff passes start here when the job has no last audited commit.
FIRST_RUN_WINDOW = "7.days.ago"
# The most changed files one diff pass audits. The envelope counts the rest
# as skipped_files, and the run comment names the count. The subsystem pass
# has no cap: it is the rotation's whole subsystem.
DIFF_MAX_FILES = 300


def _git(repo: str, *args: str, check: bool = True) -> subprocess.CompletedProcess:
    return subprocess.run(
        ["git", "-C", repo, *args], check=check, capture_output=True, text=True
    )


def _commit(repo: str, ref: str) -> str:
    return _git(repo, "rev-parse", "--verify", f"{ref}^{{commit}}").stdout.strip()


def first_commit(repo: str, head: str) -> str:
    """The oldest root commit of ``head``. Its range covers every file."""
    roots = _git(repo, "rev-list", "--max-parents=0", head).stdout.split()
    return roots[-1]


def default_base(repo: str, head: str) -> str:
    """The first-parent commit a week before ``head``, else the first commit."""
    base = _git(
        repo, "rev-list", "-1", "--first-parent", f"--before={FIRST_RUN_WINDOW}", head
    ).stdout.strip()
    return base or first_commit(repo, head)


def _exists(repo: str, head: str, path: str) -> bool:
    return _git(repo, "cat-file", "-e", f"{head}:{path}", check=False).returncode == 0


def passes(
    repo: str, base: str, head: str, subsystem: str, diff_roots: Sequence[str]
) -> list[tuple[str, str]]:
    """The (range, subsystem) of each harness run, diff passes first."""
    out = []
    if base != head:
        for root in diff_roots:
            changed = _git(
                repo, "diff", "--quiet", base, head, "--", root, check=False
            ).returncode
            if changed == 1 and _exists(repo, head, root):
                out.append((f"{base}..{head}", root))
    out.append((f"{first_commit(repo, head)}..{head}", subsystem))
    return out


def _clip(value):
    if isinstance(value, str):
        return value if len(value) <= FIELD_LIMIT else value[:FIELD_LIMIT] + "..."
    if isinstance(value, list):
        return [_clip(v) for v in value]
    if isinstance(value, dict):
        return {k: _clip(v) for k, v in value.items()}
    return value


def _dumps(value) -> str:
    # ASCII only, one line.
    return json.dumps(value, ensure_ascii=True, separators=(",", ":"))


def result_line(header: dict, records: list[dict]) -> tuple[str, int]:
    """The envelope as one line under ENVELOPE_BUDGET, and the dropped count."""
    kept = [
        {k: v if k in _EXACT else _clip(v) for k, v in r.items()}
        for r in sorted(records, key=lambda r: _RANK.get(r.get("severity"), 4))
    ]
    while True:
        dropped = len(records) - len(kept)
        line = _dumps({**header, "dropped": dropped, "records": kept})
        if len(line) <= ENVELOPE_BUDGET or not kept:
            return line, dropped
        kept.pop()


def check_line(line: str) -> str:
    """The digest and length the job checks the copied result line against."""
    digest = hashlib.sha256(line.encode()).hexdigest()
    return f"{CHECK_PREFIX}sha256={digest} bytes={len(line.encode())}"


def _parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        prog="intsec-weekly", description=__doc__.split("\n")[0]
    )
    p.add_argument("--repo", required=True, help="throwaway clone of the repository")
    p.add_argument("--head", default="HEAD", help="the commit to audit")
    p.add_argument("--base", default="", help="the last audited commit, if any")
    p.add_argument("--subsystem", required=True, help="this run's rotation entry")
    p.add_argument(
        "--diff-root", action="append", default=[], help="a root for the diff passes"
    )
    p.add_argument("--known", help="file with one known fingerprint per line")
    p.add_argument("--model", default=os.environ.get("INTSEC_MODEL"))
    p.add_argument("--skills-dir")
    p.add_argument("--no-skills", action="store_true")
    p.add_argument("--no-mandoline", action="store_true")
    p.add_argument(
        "--toolchain-problem",
        action="append",
        default=[],
        choices=TOOLCHAIN_PROBLEMS,
        help="a problem audit.sh found with the image's tools",
    )
    return p


def main(argv: Sequence[str] | None = None, backend: Backend | None = None) -> int:
    args = _parser().parse_args(argv)
    head = _commit(args.repo, args.head)
    base = _commit(args.repo, args.base) if args.base else default_base(args.repo, head)
    if (
        _git(
            args.repo, "merge-base", "--is-ancestor", base, head, check=False
        ).returncode
        != 0
    ):
        # A rewritten main makes the range meaningless: audit nothing.
        print(f"intsec-weekly: {base} is not an ancestor of {head}", file=sys.stderr)
        return 2
    known: list[str] = []
    if args.known:
        with open(args.known) as f:
            known = [line.strip() for line in f if line.strip()]
    flags = []
    if args.model:
        flags += ["--model", args.model]
    if args.skills_dir:
        flags += ["--skills-dir", args.skills_dir]
    if args.no_skills:
        flags.append("--no-skills")
    if args.no_mandoline:
        flags.append("--no-mandoline")

    records: dict[str, dict] = {}
    skipped_files = 0
    with tempfile.TemporaryDirectory(prefix="intsec-weekly-") as work:
        known_file = os.path.join(work, "known.txt")
        out = os.path.join(work, "records.json")
        plan = passes(args.repo, base, head, args.subsystem, args.diff_root)
        for i, (git_range, subsystem) in enumerate(plan):
            # A later pass skips what an earlier pass verified.
            with open(known_file, "w") as f:
                f.writelines(f"{fp}\n" for fp in [*known, *records])
            cap = []
            if i < len(plan) - 1:  # a diff pass; the last is the subsystem's
                cap = ["--max-files", str(DIFF_MAX_FILES)]
                skipped_files += pipeline.resolve_scope(
                    args.repo, git_range, subsystem, DIFF_MAX_FILES
                ).skipped_files
            rc = cli.main(
                [
                    "--repo",
                    args.repo,
                    "--range",
                    git_range,
                    "--subsystem",
                    subsystem,
                    "--out",
                    out,
                    "--known",
                    known_file,
                    *cap,
                    *flags,
                ],
                backend=backend,
            )
            if rc != 0:
                print(
                    f"intsec-weekly: pass {subsystem} failed (rc={rc})", file=sys.stderr
                )
                return rc
            with open(out) as f:
                for record in json.load(f):
                    records.setdefault(record["fingerprint"], record)
    line, dropped = result_line(
        {
            "version": ENVELOPE_VERSION,
            "base": base,
            "head": head,
            "subsystem": args.subsystem,
            "skipped_files": skipped_files,
            "toolchain_ok": not args.toolchain_problem,
            "toolchain_problems": sorted(set(args.toolchain_problem)),
        },
        list(records.values()),
    )
    if dropped:
        print(f"intsec-weekly: {dropped} record(s) over the budget", file=sys.stderr)
    print(RESULT_PREFIX + line)
    print(check_line(line))
    return 0


if __name__ == "__main__":
    sys.exit(main())
