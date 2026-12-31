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
HOLDOUT_SCHEMA = "reviewer_replay_holdout_v1"
_MAX_FINDING_ID_BYTES = 100  # maxFindingIDBytes in v2/worker/review/verify.go


def rate(label, hits, total):
    value = f"{hits / total:.1%}" if total else "unavailable"
    print(f"{label}: {value} ({hits}/{total})")


def check_cases(cases, *, holdout=False):
    """Return the first problem with the eval manifest cases, or None.

    Every case needs valid 40-hex base and head commits. A private manifest
    has only the holdout split. A case with an "escape" key replays a
    defect that reached main (HOME-1520): it needs an answer, and one escape
    has at most one case. A "caught" case records a defect the reviewer
    already blocks. A control case (answer is None) must not set "escape"
    or split "caught".
    """
    # invariant: HOME-1520-4
    seen_escapes = set()
    seen_non_escape_heads = set()
    allowed = ("holdout",) if holdout else _VALID_SPLITS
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
        if split not in allowed:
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


def check_holdout(cases, rubrics, package, public):
    """Validate one private split before packaging it or paying for a review."""
    limit = package["max_control_false_blocks"]
    if package != {"schema": HOLDOUT_SCHEMA, "max_control_false_blocks": limit}:
        raise ValueError("invalid package metadata")
    if type(limit) is not int or limit < 0:
        raise ValueError("max_control_false_blocks must be a non-negative integer")
    if problem := check_cases(cases, holdout=True) or check_rubrics(cases, rubrics):
        raise ValueError(problem)
    visible = {case["head"] for case in public}
    heads = {}
    for case in cases:
        pr, base, head = case["pr"], case["base"], case["head"]
        if type(pr) is not int or pr <= 0 or head in visible:
            raise ValueError("invalid PR or public replay head")
        identity = (pr, base, case["answer"] is None)
        if heads.setdefault(head, identity) != identity:
            raise ValueError("conflicting cases for one head")
    if len({pr for pr, _, _ in heads.values()}) != len(heads):
        raise ValueError("a PR has more than one head")
    if {control for _, _, control in heads.values()} != {True, False}:
        raise ValueError("holdout needs a defect and a control")
    return limit


def case_key(case):
    """The key of a case in the saved results and in rubrics.json."""
    return case.get("escape") or case["head"]


def load_rubrics(path):
    return json.loads(Path(path).read_text(encoding="utf-8"))


def check_rubrics(cases, rubrics):
    """Return the first problem with the matching rubrics, or None.

    Each case with an answer has one rubric, and each rubric has a case. The key
    is the escape, or the head of a case without one. A rubric has path_patterns
    and concept_groups, which are lists of regular expressions.
    """
    if not isinstance(rubrics, dict):
        return "the rubrics are not an object"
    defects = {case_key(case) for case in cases if case["answer"] is not None}
    if missing := sorted(defects - rubrics.keys()):
        return f"defect {missing[0]} has no rubric"
    if unknown := sorted(rubrics.keys() - defects):
        return f"rubric {unknown[0]} has no defect case"
    for key, rubric in rubrics.items():
        if not isinstance(rubric, dict) or rubric.keys() != {
            "path_patterns",
            "concept_groups",
        }:
            return f"rubric {key} needs path_patterns and concept_groups"
        groups = rubric["concept_groups"]
        if not isinstance(groups, list) or len(groups) < 2:
            return f"rubric {key} needs two or more concept groups"
        for patterns in (rubric["path_patterns"], *groups):
            if not isinstance(patterns, list) or not patterns:
                return f"rubric {key} has an empty list of patterns"
            for pattern in patterns:
                try:
                    empty = re.compile(pattern, re.IGNORECASE).search("")
                except (re.error, TypeError):
                    return f"rubric {key} has an invalid pattern: {pattern!r}"
                if empty:
                    return f"rubric {key} has a pattern for each text: {pattern!r}"
    return None


def duplicate_finding_id(findings):
    """Return an ID that two findings have after the service cuts it, or None."""
    seen = set()
    for finding in findings:
        name = str(finding["id"]).strip().encode("utf-8")[:_MAX_FINDING_ID_BYTES]
        name = name.decode("utf-8", "ignore")
        if name in seen:
            return finding["id"]
        seen.add(name)
    return None


def is_blocking(finding, blocking_ids):
    """Tell whether this finding fails the check. A low or deferred one never does."""
    return (
        finding["id"] in blocking_ids
        and str(finding.get("severity") or "").strip().lower() != "low"
        and not finding.get("defer")
    )


def match_finding_rubric(case, findings, rubric, blocking_ids=None):
    """Return the finding that names the defect of case, or None.

    The finding must name a file of path_patterns in its path or its text. The text
    must match one pattern of each concept group. A finding that blocks comes before
    the others. The caller must check this object, because an ID can name another one.
    """
    # invariant: HOME-2829-4
    if case["answer"] is None:
        return None

    def found(patterns, text):
        return any(re.search(p, text, re.IGNORECASE) for p in patterns)

    matched = []
    for finding in findings:
        text = " ".join(
            " ".join(str(finding.get(field) or "").split())
            for field in ("id", "title", "detail", "cause")
        )
        where = f"{finding.get('path') or ''} {text}"
        if found(rubric["path_patterns"], where) and all(
            found(group, text) for group in rubric["concept_groups"]
        ):
            matched.append(finding)
    blocking = [f for f in matched if is_blocking(f, blocking_ids or ())]
    return next(iter(blocking + matched), None)


def replay(executable, case, interactive=True):
    base, head = case["base"], case["head"]
    diff = subprocess.check_output(["git", "diff", "--no-ext-diff", base, head, "--"])
    result = subprocess.run(
        [executable, base, head], input=diff, stdout=subprocess.PIPE, check=True
    )
    row = json.loads(result.stdout)
    row["base"] = base
    row["matched_id"] = None
    if interactive and case["answer"] is not None and row["findings"]:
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
    public = Path(__file__).with_name("cases.json")
    parser.add_argument("--cases", type=Path, default=public)
    parser.add_argument(
        "--split", choices=("scored", "tuning", "holdout"), default="scored"
    )
    parser.add_argument("--output", type=Path, help="save per-case replay evidence")
    parser.add_argument(
        "--match-mode",
        choices=("interactive", "rubric"),
        help="who matches a finding to a defect (default: interactive, or rubric with --gate)",
    )
    parser.add_argument(
        "--rubrics", type=Path, default=Path(__file__).with_name("rubrics.json")
    )
    parser.add_argument(
        "--gate",
        action="store_true",
        help="print METRIC lines and exit 1 for a missed defect or an incomplete replay",
    )
    args = parser.parse_args()
    if args.gate and args.match_mode == "interactive":
        parser.error("--gate asks nobody: it needs --match-mode=rubric")
    rubric_mode = args.gate or args.match_mode == "rubric"

    def incomplete(message):
        if args.gate:
            sys.exit(f"incomplete replay: {message}")
        parser.error(message)

    if args.output and not args.reviewer:
        parser.error("--output requires --reviewer")
    output = args.output or Path("results.json")
    if args.reviewer and (output.exists() or output.is_symlink()):
        parser.error(f"evidence destination already exists: {output}")
    private = args.split == "holdout"
    if private and args.cases.samefile(public):
        parser.error("holdout requires a private --cases file")
    cases = json.loads(args.cases.read_text())
    problem = check_cases(cases, holdout=private)
    if problem:
        parser.error(problem)
    rubrics = {}
    if rubric_mode:
        rubrics = load_rubrics(args.rubrics)
        problem = check_rubrics(cases, rubrics)
        if problem:
            parser.error(problem)
    results = json.loads(args.results.read_text()) if args.results else {}
    agent = check = blocks = defects = controls = 0
    head_counts = Counter(case["head"] for case in cases)
    heads = {}
    for case in cases:
        if case["split"] != args.split:
            continue
        head = case["head"]
        key = f"{head}/{case['escape']}" if "escape" in case else head
        # The rubrics find each defect of one head in the same review.
        if args.reviewer and not rubric_mode:
            row = replay(args.reviewer, case)
        elif args.reviewer:
            if head not in heads:
                heads[head] = replay(args.reviewer, case, interactive=False)
            row = dict(heads[head])
        elif key in results:
            row = results[key]
        elif rubric_mode or head_counts[head] == 1:
            row = results.get(head, {})
        else:
            parser.error(f"missing case-specific replay for {key}")
        if row.get("base") != case["base"] or row.get("conclusion") not in (
            "failure",
            "success",
        ):
            incomplete(f"missing or incomplete replay for {head}")
        if rubric_mode:
            if not all(
                isinstance(row.get(f), list) for f in ("findings", "blocking_ids")
            ):
                incomplete(f"no findings list for {head}")
        if duplicate := duplicate_finding_id(row["findings"]):
            incomplete(f"two findings have the ID {duplicate!r} on {head}")
        if rubric_mode:
            finding = match_finding_rubric(
                case,
                row["findings"],
                rubrics.get(case_key(case)),
                row["blocking_ids"],
            )
            row = row | {"matched_id": finding and finding["id"]}
        matched = row["matched_id"]
        findings = {f["id"]: f for f in row["findings"]}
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
            check += (
                failed
                and matched is not None
                and is_blocking(findings[matched], row["blocking_ids"])
            )
    if args.reviewer:
        with output.open("x", encoding="utf-8") as evidence:
            json.dump(results, evidence, indent=2)
            evidence.write("\n")
    rate("Agent finding recall", agent, defects)
    rate("Check conclusion recall", check, defects)
    rate("Control false-block rate", blocks, controls)
    if args.gate:
        if not defects or not controls:
            incomplete(f"the {args.split} split needs a defect and a control")
        unique_prs = len({c["head"] for c in cases if c["split"] == args.split})
        print(f"METRIC false_accepts={defects - check}")
        print(f"METRIC control_false_blocks={blocks}")
        print(f"METRIC control_false_block_rate={blocks / controls:.4f}")
        print(f"METRIC unique_prs={unique_prs}")
        if defects != check:
            sys.exit(1)


if __name__ == "__main__":
    main()
