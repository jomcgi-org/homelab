"""Score independently adjudicated historical reviewer replays."""

import argparse
import json
import re
import subprocess
import sys
from collections import Counter
from pathlib import Path

_HEX40 = re.compile(r"^[0-9a-f]{40}$")
_VALID_SPLITS = ("scored", "tuning", "caught")


def rate(label, hits, total):
    value = f"{hits / total:.1%}" if total else "unavailable"
    print(f"{label}: {value} ({hits}/{total})")


def check_cases(cases):
    """Return the first problem with the eval manifest cases, or None.

    Every case needs valid 40-hex base and head commits and a split in
    ("scored", "tuning", "caught"). A case with an "escape" key replays a
    defect that reached main (HOME-1520): it needs an answer, and one escape
    has at most one case. A "caught" case records a defect the reviewer
    already blocks; score.py reads only the scored and tuning splits. A
    control case (answer is None) must not set "escape" or split "caught".
    """
    # invariant: HOME-1520-4
    seen_escapes = set()
    seen_non_escape_heads = set()
    for case in cases:
        for field in ("base", "head"):
            sha = case.get(field)
            if not isinstance(sha, str) or not _HEX40.fullmatch(sha):
                return f"case has invalid {field} SHA: {sha!r}"
        base, head = case["base"], case["head"]
        if base == head:
            return f"case {head} has identical base and head"
        split = case.get("split")
        escape = case.get("escape")
        if split not in _VALID_SPLITS:
            label = f"escape {escape}" if escape is not None else f"case {head}"
            return f"{label} has split {split}"
        if "answer" not in case:
            return f"case {head} is missing answer"
        answer = case["answer"]
        if escape is not None:
            if escape in seen_escapes:
                return f"second case for escape {escape}"
            seen_escapes.add(escape)
            if not isinstance(answer, str) or not answer.strip():
                return f"escape {escape} has no answer"
            if split == "caught" and not case.get("caught_by"):
                return f"escape {escape} is caught without the blocking finding"
            continue
        if "escape" in case:
            return f"case {head} has null escape"
        if head in seen_non_escape_heads:
            return f"duplicate non-escape head {head}"
        seen_non_escape_heads.add(head)
        if answer is None:
            if split == "caught":
                return f"control {head} cannot have split caught"
        else:
            if not isinstance(answer, str) or not answer.strip():
                return f"case {head} has empty answer"
            if split == "caught" and not case.get("caught_by"):
                return f"case {head} is caught without the blocking finding"
    return None


def replay(executable, case):
    base, head = case["base"], case["head"]
    diff = subprocess.check_output(["git", "diff", "--no-ext-diff", base, head, "--"])
    result = subprocess.run(
        [executable, base, head], input=diff, stdout=subprocess.PIPE, check=True
    )
    row = json.loads(result.stdout)
    row["base"] = base
    row["matched_id"] = None
    if case["answer"] is not None and row["findings"]:
        print(json.dumps(row, indent=2), case["answer"], sep="\n", file=sys.stderr)
        print(
            "Matching finding ID (empty for miss): ",
            end="",
            file=sys.stderr,
            flush=True,
        )
        row["matched_id"] = input().strip() or None
    return row


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("results", nargs="?", type=Path)
    source.add_argument("--reviewer", metavar="EXECUTABLE")
    parser.add_argument("--split", choices=("scored", "tuning"), default="scored")
    parser.add_argument("--output", type=Path, help="save per-case replay evidence")
    args = parser.parse_args()
    if args.output and not args.reviewer:
        parser.error("--output requires --reviewer")
    output = args.output or Path("results.json")
    if args.reviewer and (output.exists() or output.is_symlink()):
        parser.error(f"evidence destination already exists: {output}")
    cases = json.loads(Path(__file__).with_name("cases.json").read_text())
    problem = check_cases(cases)
    if problem:
        parser.error(problem)
    results = json.loads(args.results.read_text()) if args.results else {}
    agent = check = blocks = defects = controls = 0
    head_counts = Counter(case["head"] for case in cases)
    for case in cases:
        if case["split"] != args.split:
            continue
        head = case["head"]
        key = f"{head}/{case['escape']}" if "escape" in case else head
        if args.reviewer:
            row = replay(args.reviewer, case)
        elif key in results:
            row = results[key]
        elif head_counts[head] == 1:
            row = results.get(head, {})
        else:
            parser.error(f"missing case-specific replay for {key}")
        if row.get("base") != case["base"] or row.get("conclusion") not in (
            "failure",
            "success",
        ):
            parser.error(f"missing or incomplete replay for {head}")
        matched = row["matched_id"]
        findings = {f["id"] for f in row["findings"]}
        blocking = set(row["blocking_ids"])
        if case["answer"] is None and matched is not None:
            parser.error(f"control case {head} cannot have matched_id")
        if matched is not None and (not matched or matched not in findings):
            parser.error(f"unknown matched finding on {head}")
        results[key] = row
        failed = row["conclusion"] == "failure"
        if case["answer"] is None:
            controls += 1
            blocks += failed
        else:
            defects += 1
            agent += matched is not None
            # invariant: HOME-171-1
            check += failed and matched is not None and matched in blocking
    if args.reviewer:
        with output.open("x", encoding="utf-8") as evidence:
            json.dump(results, evidence, indent=2)
            evidence.write("\n")
    rate("Agent finding recall", agent, defects)
    rate("Check conclusion recall", check, defects)
    rate("Control false-block rate", blocks, controls)


if __name__ == "__main__":
    main()
