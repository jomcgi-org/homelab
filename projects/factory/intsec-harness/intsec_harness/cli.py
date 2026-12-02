"""Command line: one git range, one subsystem, JSON records out.

    python -m intsec_harness --repo . --range BASE..HEAD \\
        --subsystem projects/factory/broker --model claude-mythos-5-2 \\
        --out findings.json
"""

from __future__ import annotations

import argparse
import json
import os
import sys
from collections.abc import Sequence

from . import pipeline, skills
from .agent import AgentError, Backend, ClaudeCLI
from .prompts import SYSTEM_PROMPT


def _parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        prog="intsec-harness", description=__doc__.split("\n")[0]
    )
    p.add_argument("--repo", default=".", help="git repository to audit")
    p.add_argument("--range", required=True, dest="git_range", help="BASE..HEAD")
    p.add_argument("--subsystem", required=True, help="repo-relative path")
    p.add_argument("--out", help="write the JSON array here instead of stdout")
    p.add_argument("--model", default=os.environ.get("INTSEC_MODEL"))
    p.add_argument("--find-runs", type=int, default=1)
    p.add_argument(
        "--max-files",
        type=int,
        default=0,
        help="audit at most this many changed files; 0 means all",
    )
    p.add_argument("--known", help="file with one known fingerprint per line")
    p.add_argument("--transcript-dir", help="write agent transcripts here")
    p.add_argument(
        "--skills-dir",
        help="cache dir for trailofbits/skills; replaced if it is not the clean pinned checkout",
    )
    p.add_argument(
        "--no-skills", action="store_true", help="do not load trailofbits/skills"
    )
    p.add_argument(
        "--no-mandoline", action="store_true", help="hide mandoline from the agents"
    )
    return p


def main(argv: Sequence[str] | None = None, backend: Backend | None = None) -> int:
    args = _parser().parse_args(argv)
    scope = pipeline.resolve_scope(
        args.repo, args.git_range, args.subsystem, args.max_files
    )
    if scope.skipped_files:
        pipeline.log(
            f"{scope.skipped_files} changed file(s) over --max-files are not audited"
        )
    if backend is None:
        if not args.model:
            print(
                "intsec-harness: --model or INTSEC_MODEL is required", file=sys.stderr
            )
            return 2
        plugins = (
            [] if args.no_skills else skills.plugin_dirs(skills.fetch(args.skills_dir))
        )
        backend = ClaudeCLI(
            args.model,
            system_prompt=SYSTEM_PROMPT,
            plugin_dirs=plugins,
            transcript_dir=args.transcript_dir,
        )
    known = []
    if args.known:
        with open(args.known) as f:
            known = [line.strip() for line in f if line.strip()]
    try:
        records = pipeline.run(
            scope,
            backend,
            find_runs=args.find_runs,
            mandoline=False if args.no_mandoline else None,
            known_fingerprints=known,
        )
    except AgentError as e:
        # A failed run writes no records: an empty array would read as clean.
        print(f"intsec-harness: run failed: {e}", file=sys.stderr)
        return 1
    out = json.dumps(records, indent=2) + "\n"
    if args.out:
        with open(args.out, "w") as f:
            f.write(out)
    else:
        sys.stdout.write(out)
    pipeline.log(f"{len(records)} verified record(s)")
    return 0
