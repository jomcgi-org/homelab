#!/usr/bin/env python3
"""Review the pinned pull requests with a live model and score the findings.

turn-agent runs this file from the root-owned oracle directory of the replay
evaluator, after the candidate wrote its prompts and each of its processes ended:

    runner --mode gate1|gate2 --prompts FILE --work DIR --bundle FILE
    runner --mode gate1 --prompts FILE --work DIR --split holdout --max-prs N

REPLAY_MODEL names the model. The reviewer reaches it through factory-broker, and
broker-meter counts the cost, so this file prints no cost.

Exit codes: 0 is a complete replay that found each known defect, and 3 is a complete
decision against the candidate. Each other code is an incomplete replay, which is no
decision (FACT-10).
"""

# invariant: HOME-2829-2

import argparse
import contextlib
import hashlib
import json
import os
import posixpath
import re
import shutil
import signal
import subprocess
import sys
import threading
from concurrent.futures import ThreadPoolExecutor, as_completed
from pathlib import Path, PurePosixPath

PASSED, INCOMPLETE, REJECTED = 0, 1, 3  # turn-agent/replay.go has the same codes
PROMPTS_SCHEMA = "reviewer_replay_prompts_v1"
FIXTURE_SCHEMA = "reviewer_replay_fixture_v1"
IMAGE_FIXTURES = Path("/opt/factory-eval/live-fixtures")
REVIEWER = ("/usr/local/bin/turn-agent", "replay-case")
# The grant of the evaluator turn permits as many calls at the same time.
PARALLEL = 4
# Shorter than the shortest gate, so that a stuck reviewer has its own message.
CASE_TIMEOUT_S = 840
MAX_OUTPUT_BYTES = 64 << 20
# The answers must not be in a workspace, also when it is a checkout.
ANSWERS = PurePosixPath("projects/factory/reviewer/eval")

SEVERITIES = ("critical", "high", "medium", "low")
BLOCKING = ("critical", "high", "medium")
MAX_FINDING_ID_BYTES = 100
WORKSPACE = PurePosixPath("/workspace")  # replayWorkspace in turn-agent/replay.go
# The other fields of review.Finding. A finding can leave them out or set them to null.
OPTIONAL_FIELDS = {
    "line": int,
    "start_line": int,
    "defer": bool,
    "earlier": bool,
    "live_only": bool,
    "cause": str,
    "kind": str,
    "rollout_evidence": str,
    "rollout_check": str,
    "decision_option": str,
    "unconfirmed": str,
}
_FENCED_OBJECT = re.compile(r"```(?:json\w*)?\s*\{", re.IGNORECASE | re.ASCII)
_HUNK = re.compile(r"@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@")


class Rejected(Exception):
    """The candidate is wrong."""


class Incomplete(Exception):
    """The replay cannot decide."""


# --- Inputs. ------------------------------------------------------------------


def scored_cases(oracle):
    """The base of each scored head, even when several defects share it."""
    cases = json.loads((oracle / "cases.json").read_text(encoding="utf-8"))
    return {c["head"]: c["base"] for c in cases if c["split"] == "scored"}


def load_fixtures(directory, scored):
    manifest = json.loads((directory / "manifest.json").read_text(encoding="utf-8"))
    if manifest["schema"] != FIXTURE_SCHEMA:
        raise Incomplete("the fixtures have another schema")
    fixtures = {}
    for entry in manifest["cases"]:
        if type(entry["pr"]) is not int or entry["file"] != f"{entry['pr']}.json":
            raise Incomplete("the fixture name does not match its PR")
        raw = (directory / entry["file"]).read_bytes()
        if hashlib.sha256(raw).hexdigest() != entry["sha256"]:
            raise Incomplete(f"{entry['file']} is not the file of the manifest")
        fixture = json.loads(raw)
        if fixture["head"] in fixtures or any(
            entry[k] != fixture[k] for k in ("pr", "base", "head")
        ):
            raise Incomplete("the fixture does not match the manifest")
        fixtures[fixture["head"]] = fixture
    if {head: f["base"] for head, f in fixtures.items()} != scored:
        raise Incomplete("the fixtures do not belong to cases.json")
    return fixtures


def holdout_inputs(args):
    # score.py belongs to the image, beside the runner. Never import code from
    # the package or let a package select a scoring program.
    import score as scorer

    private = args.holdout_dir or args.oracle / "holdout"
    package = json.loads((private / "package.json").read_text())
    cases = json.loads((private / "cases.json").read_text())
    public = json.loads((args.oracle / "cases.json").read_text())
    rubrics = scorer.load_rubrics(private / "rubrics.json")
    limit = scorer.check_holdout(cases, rubrics, package, public)
    scored = {c["head"]: c["base"] for c in cases}
    if args.mode != "gate1" or not args.max_prs or len(scored) > args.max_prs:
        raise Incomplete("invalid gate or PR limit")
    fixtures = load_fixtures(private / "fixtures", scored)
    for case in cases:
        fixture = fixtures[case["head"]]
        if fixture["pr"] != case["pr"] or not fixture["files"]:
            raise Incomplete("missing or mismatched PR")
    names = {"manifest.json"} | {f"{c['pr']}.json" for c in cases}
    if names != {p.name for p in (private / "fixtures").iterdir()}:
        raise Incomplete("unexpected fixtures")
    args.bundle = private / "replay-cases.bundle"
    return private, limit, scored, fixtures


def load_prompts(path, scored):
    """The prompt of each head. The candidate wrote the file, so trust nothing."""
    try:
        staged = json.loads(path.read_text(encoding="utf-8"))
        if staged["schema"] != PROMPTS_SCHEMA:
            raise Rejected("the staged prompts have another schema")
        prompts = {}
        for case in staged["cases"]:
            head, base, prompt = case["head"], case["base"], case["prompt"]
            if head in prompts:
                raise Rejected("two staged prompts have the same head")
            if head not in scored or base != scored[head]:
                raise Rejected("a staged prompt has an unknown head or base")
            if not isinstance(prompt, str) or not prompt.strip():
                raise Rejected("a staged prompt is empty")
            prompt.encode("utf-8")
            prompts[head] = prompt
    except (ValueError, KeyError, TypeError, RecursionError) as err:
        raise Rejected(
            f"the staged prompts are not readable: {type(err).__name__}"
        ) from None
    if len(prompts) != len(scored):
        raise Rejected(f"{len(prompts)} of {len(scored)} prompts are staged")
    return prompts


# --- The workspace of one pull request. ----------------------------------------


def workspace_path(workspace, name):
    path = PurePosixPath(name)
    if path.is_absolute() or ".." in path.parts or not path.parts:
        raise Incomplete(f"unsafe path in a fixture: {name!r}")
    target = workspace / path
    target.parent.mkdir(parents=True, exist_ok=True)
    return target


def post_image(patch, complete):
    """The lines of the file after the change, as far as the diff has them.

    Each line keeps its number. The first line of a part that the diff does not have
    says so, and the others are empty.
    """
    lines = []
    end_of_file = True
    last = ""

    def unseen(upto):
        if upto > len(lines):
            gap = f"[lines {len(lines) + 1} to {upto} are unchanged and not in this checkout]"
            lines.extend([gap] + [""] * (upto - len(lines) - 1))

    for raw in patch.split("\n"):
        if hunk := _HUNK.match(raw):
            start, count = int(hunk[1]), int(hunk[2] or 1)
            unseen(start - 1 if count else start)
        elif raw[:1] in ("+", " "):
            lines.append(raw[1:])
        elif raw.startswith("\\") and last != "-":
            end_of_file = False
        last = raw[:1]
    if not complete:
        lines.append("[the rest of the file is unchanged and not in this checkout]")
        end_of_file = True
    return "\n".join(lines) + ("\n" if end_of_file and lines else "")


def stage_from_patches(workspace, fixture):
    for file in fixture["files"]:
        if file["status"] == "removed":
            continue
        target = workspace_path(workspace, file["path"])
        text = "[this file has no text diff, and its content is not in this checkout]\n"
        if file["patch"]:
            text = post_image(file["patch"], file["status"] == "added")
        target.write_text(text, encoding="utf-8")


def git(repository, *args, **env):
    return subprocess.check_output(
        ["git", f"--git-dir={repository}", *args],
        stdin=subprocess.DEVNULL,
        stderr=sys.stderr,
        text=True,
        env=os.environ
        | {"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull}
        | env,
    )


def unbundle(bundle, repository):
    git(repository, "init", "--quiet", "--bare")
    refs = git(repository, "bundle", "unbundle", str(bundle))
    return {line.split()[0] for line in refs.splitlines()}


def stage_from_repository(workspace, repository, head):
    """Check out the tree of head. The workspace has no .git and no answers."""
    index = str(workspace.with_suffix(".index"))
    git(repository, "read-tree", head, GIT_INDEX_FILE=index)
    # Exclude the answers and any tracked link at the patch path before checkout.
    git(
        repository,
        f"--work-tree={workspace}",
        "rm",
        "--cached",
        "--quiet",
        "--force",
        "-r",
        "--ignore-unmatch",
        "--",
        str(ANSWERS),
        ".factory-review",
        GIT_INDEX_FILE=index,
    )
    git(
        repository,
        f"--work-tree={workspace}",
        "checkout-index",
        "--all",
        "--force",
        f"--prefix={workspace}/",
        GIT_INDEX_FILE=index,
    )


def combined_diff(files):
    out = []
    for f in files:
        old, new = f["previous_path"] or f["path"], f["path"]
        out.append(f"diff --git a/{old} b/{new}")
        out.append("--- " + ("/dev/null" if f["status"] == "added" else f"a/{old}"))
        out.append("+++ " + ("/dev/null" if f["status"] == "removed" else f"b/{new}"))
        out.append(f["patch"] or "Binary files differ")
    return "\n".join(out) + "\n"


def stage(workspace, fixture, repository=None):
    workspace.mkdir()
    if repository:
        stage_from_repository(workspace, repository, fixture["head"])
    else:
        stage_from_patches(workspace, fixture)
    patch = workspace_path(workspace, ".factory-review/pr.patch")
    patch.write_text(combined_diff(fixture["files"]), encoding="utf-8")


# --- One review. ---------------------------------------------------------------


def stream_events(stream):
    events = [json.loads(line) for line in stream.splitlines() if line.strip()]
    return [event for event in events if isinstance(event, dict)]


def last_message(events):
    """The final text of the stream-json output of the CLI."""
    result = None
    for event in events:
        if event.get("type") == "result":
            result = event
    if result is None:
        raise Incomplete("the reviewer gave no result")
    if result.get("is_error") or result.get("subtype") != "success":
        # 402 and 429 are the budget of the replay account and the rate limit.
        status = result.get("api_error_status")
        detail = f", HTTP {status}" if isinstance(status, int) else ""
        raise Incomplete(f"the reviewer ended with an error{detail}")
    if not isinstance(result.get("result"), str):
        raise Incomplete("the result of the reviewer has no text")
    return result["result"]


def read_files(events):
    """The file of each Read call, as turn-agent/runner.go counts the coverage."""
    paths = set()
    for event in events:
        message = event.get("message")
        if event.get("type") != "assistant" or not isinstance(message, dict):
            continue
        blocks = message.get("content")
        for block in blocks if isinstance(blocks, list) else ():
            if (
                isinstance(block, dict)
                and block.get("type") == "tool_use"
                and block.get("name") == "Read"
                and isinstance(block.get("input"), dict)
                and isinstance(block["input"].get("file_path"), str)
            ):
                paths.add(block["input"]["file_path"])
    return paths


def check_coverage(paths, files):
    """FACT-10: the reviewer opened each changed file that still exists."""
    inspected = set()
    for path in paths:
        path = PurePosixPath(posixpath.normpath(WORKSPACE / path.strip()))
        if path.is_relative_to(WORKSPACE):
            inspected.add(str(path.relative_to(WORKSPACE)))
    targets = {posixpath.normpath(f["path"]) for f in files if f["status"] != "removed"}
    if skipped := sorted(targets - inspected):
        raise Incomplete(
            f"the reviewer did not read {len(skipped)} of {len(targets)} changed files,"
            f" such as {skipped[0]}"
        )


def adapter_report(stream):
    """The report of a test adapter without a stream: one object with inspected_files."""
    try:
        value = json.loads(stream, parse_constant=_constant)
    except ValueError:
        return None
    if not isinstance(value, dict) or "findings" not in value:
        return None
    paths = value.get("inspected_files", [])
    if not isinstance(paths, list) or not all(isinstance(p, str) for p in paths):
        raise Incomplete("the inspected_files are not a list of paths")
    return stream, paths


def _constant(name):
    raise ValueError(name)


def parse_report(text):
    """The findings of a report, as review.ParseReviewReport reads it.

    This is stricter in two points: a finding has a path, a title and a detail, and no
    two findings have one ID, because blocking_ids and the score name a finding by it.
    """
    decoder = json.JSONDecoder(parse_constant=_constant)
    rest = text.strip()
    objects = []
    if rest.startswith("{"):
        objects.append(json.loads(rest, parse_constant=_constant))
    else:
        while start := _FENCED_OBJECT.search(rest):
            rest = rest[start.end() - 1 :]
            value, end = decoder.raw_decode(rest)
            objects.append(value)
            rest = rest[end:].strip()
            if not rest.startswith("```"):
                raise Incomplete("a JSON block does not end after its object")
    reports = [o for o in objects if o.get("findings") is not None]
    if len(reports) != 1:
        raise Incomplete(f"the review has {len(reports)} reports, not one")
    report = reports[0]
    summary, findings = report.get("summary"), report["findings"]
    if not isinstance(summary, str) or not summary.strip():
        raise Incomplete("the report has no summary")
    if not isinstance(findings, list):
        raise Incomplete("the findings are not a list")
    previous = report.get("previous")
    if not isinstance(previous, list | None):
        raise Incomplete("the previous findings are not a list")
    for account in previous or ():
        if not isinstance(account, dict) or not all(
            isinstance(account.get(field, ""), str)
            for field in ("id", "status", "note")
        ):
            raise Incomplete("an account of a previous finding is not valid")
    out = {}
    for finding in findings:
        row = parse_finding(finding)
        if row["id"] in out:
            raise Incomplete("two findings have the same ID")
        out[row["id"]] = row
    return list(out.values())


def parse_finding(finding):
    if not isinstance(finding, dict):
        raise Incomplete("a finding is not an object")
    row = {}
    for field in ("id", "severity", "path", "title", "detail"):
        value = finding.get(field)
        if not isinstance(value, str) or not value.strip():
            raise Incomplete(f"the {field} of a finding is not text")
        row[field] = value
    for field, kind in OPTIONAL_FIELDS.items():
        value = finding.get(field)
        value = kind() if value is None else value
        # A bool is an int in Python, but not in the Go parser.
        if type(value) is not kind or (kind is int and value < 0):
            raise Incomplete(f"the {field} of a finding has the wrong type or value")
        if field in ("line", "defer", "cause"):
            row[field] = value
    name = row["id"].strip().encode("utf-8")[:MAX_FINDING_ID_BYTES]
    row["id"] = name.decode("utf-8", "ignore")
    row["severity"] = row["severity"].strip().lower()
    if row["severity"] not in SEVERITIES:
        raise Incomplete("a finding has an unknown severity")
    return row


def is_human_gate(finding_id):
    """review.IsHumanGateFinding: a hold for a person says nothing about the code."""
    parts = finding_id.lower().split(":")
    return any(p.strip().startswith("human-gate") for p in parts[1:] or parts)


def verdict(base, findings):
    """What review.ComputeVerdict decides from the findings alone."""
    blocking = [
        f["id"]
        for f in findings
        if f["severity"] in BLOCKING and not f["defer"] and not is_human_gate(f["id"])
    ]
    return {
        "base": base,
        "findings": findings,
        "blocking_ids": blocking,
        "conclusion": "failure" if blocking else "success",
    }


class Reviews:
    """Runs the reviewers. The first failure ends the others, which cost money."""

    def __init__(self, command, model, timeout):
        self.command, self.model, self.timeout = command, model, timeout
        self.lock, self.running, self.stopped = threading.Lock(), set(), False

    def stop(self):
        with self.lock:
            self.stopped = True
            for process in self.running:
                try:
                    os.killpg(process.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass

    def review(self, case):
        """The stream of one reviewer. case has the directories workspace and root."""
        out = case / "stream.jsonl"
        errors = case / "stderr"
        with (
            (case / "prompt.md").open("rb") as stdin,
            out.open("wb") as stdout,
            errors.open("wb") as stderr,
        ):
            with self.lock:
                if self.stopped:
                    raise Incomplete("another review failed")
                process = subprocess.Popen(
                    [
                        *self.command,
                        str(case / "workspace"),
                        str(case / "root"),
                        self.model,
                    ],
                    stdin=stdin,
                    stdout=stdout,
                    stderr=stderr,
                    start_new_session=True,
                )
                self.running.add(process)
            try:
                code = process.wait(timeout=self.timeout)
            except subprocess.TimeoutExpired:
                raise Incomplete(f"no result after {self.timeout} s") from None
            finally:
                with self.lock:
                    self.running.discard(process)
                    try:
                        os.killpg(process.pid, signal.SIGKILL)
                    except ProcessLookupError:
                        pass
                process.wait()
        if code != 0:
            detail = errors.read_bytes()[-300:].decode("utf-8", "replace").split()
            raise Incomplete(f"the reviewer ended with code {code}: {' '.join(detail)}")
        if out.stat().st_size > MAX_OUTPUT_BYTES:
            raise Incomplete("the output of the reviewer is too large")
        return out.read_text(encoding="utf-8")


def replay(args, fixtures, prompts):
    repository = None
    if args.bundle:
        repository = args.work / "replay.git"
        try:
            heads = unbundle(args.bundle, repository)
        except (OSError, subprocess.CalledProcessError) as err:
            raise Incomplete("cannot unpack the replay bundle") from err
        if heads != fixtures.keys():
            raise Incomplete("the bundle does not match the scored heads")
    elif not args.adapter:
        raise Incomplete("live replay needs a Git bundle")
    reviews = Reviews(
        [args.adapter] if args.adapter else REVIEWER, args.model, args.case_timeout
    )

    def one(fixture):
        case = args.work / str(fixture["pr"])
        case.mkdir()
        (case / "root").mkdir()
        (case / "prompt.md").write_text(prompts[fixture["head"]], encoding="utf-8")
        stage(case / "workspace", fixture, repository)
        try:
            stream = reviews.review(case)
            direct = adapter_report(stream) if args.adapter else None
            if direct is None:
                events = stream_events(stream)
                direct = last_message(events), read_files(events)
            text, paths = direct
            check_coverage(paths, fixture["files"])
            findings = parse_report(text)
        except (ValueError, AttributeError, RecursionError) as err:
            # No text of the reviewer: the log goes back to the explorer.
            raise Incomplete(
                f"the report is not readable: {type(err).__name__}"
            ) from None
        finally:
            # Keep at most one checkout per active reviewer in the actor.
            if repository:
                shutil.rmtree(case / "workspace")
        return fixture["head"], verdict(fixture["base"], findings)

    results = {}
    with ThreadPoolExecutor(max_workers=args.parallel) as pool:
        futures = {pool.submit(one, f): f["pr"] for f in fixtures.values()}
        for future in as_completed(futures):
            try:
                head, row = future.result()
            except BaseException as err:
                reviews.stop()
                pool.shutdown(wait=True, cancel_futures=True)
                raise Incomplete(f"PR {futures[future]}: {err}") from err
            results[head] = row
    return results


def score(oracle, results, work, private=None, limit=None):
    """Only the visible split publishes metrics."""
    path = work / "results.json"
    path.write_text(json.dumps(results), encoding="utf-8")
    cmd = [sys.executable, oracle / "score.py", "--gate", "--match-mode=rubric"]
    if private:
        cmd.extend(
            [
                "--split",
                "holdout",
                "--cases",
                private / "cases.json",
                "--rubrics",
                private / "rubrics.json",
            ]
        )
    run = subprocess.run(
        [*cmd, path],
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=sys.stderr,
        text=True,
    )
    missed = re.search(r"^METRIC false_accepts=(\d+)$", run.stdout, re.MULTILINE)
    if missed is None or run.returncode != (0 if missed[1] == "0" else 1):
        raise Incomplete("score.py gave no decision")
    if private:
        blocks = re.search(
            r"^METRIC control_false_blocks=(\d+)$", run.stdout, re.MULTILINE
        )
        if blocks is None:
            raise Incomplete("score.py gave no control count")
        return REJECTED if run.returncode or int(blocks[1]) > limit else PASSED
    print(run.stdout, end="")
    print(f"METRIC replay_completed_prs={len(results)}")
    return PASSED if run.returncode == 0 else REJECTED


def run(argv):
    here = Path(__file__).resolve().parent
    parser = argparse.ArgumentParser(
        description=__doc__,
        formatter_class=argparse.RawDescriptionHelpFormatter,
        allow_abbrev=False,
    )
    parser.add_argument(
        "--mode",
        choices=("gate1", "gate2"),
        required=True,
        help="the gate of the caller; both have the same rules",
    )
    parser.add_argument("--prompts", type=Path, required=True)
    parser.add_argument("--work", type=Path, required=True, help="an empty directory")
    parser.add_argument("--bundle", type=Path, help="a Git bundle with each head")
    parser.add_argument("--split", choices=("dev", "holdout"), default="dev")
    parser.add_argument("--max-prs", type=int)
    parser.add_argument(
        "--holdout-dir", type=Path, help="the extracted private package"
    )
    parser.add_argument(
        "--fixtures",
        type=Path,
        default=here / "fixtures" if (here / "fixtures").is_dir() else IMAGE_FIXTURES,
    )
    parser.add_argument("--oracle", type=Path, default=here, help="for a test")
    parser.add_argument("--adapter", help="for a test: takes the place of the reviewer")
    parser.add_argument("--parallel", type=int, default=PARALLEL)
    parser.add_argument("--case-timeout", type=float, default=CASE_TIMEOUT_S)
    parser.add_argument("--model", default=os.environ.get("REPLAY_MODEL"))
    args = parser.parse_args(argv)
    if not args.model:
        parser.error("REPLAY_MODEL is not set")
    args.work = args.work.resolve()
    if args.split == "holdout":
        private, limit, scored, fixtures = holdout_inputs(args)
        prompts = load_prompts(args.prompts, scored)
        results = replay(args, fixtures, prompts)
        return score(args.oracle, results, args.work, private, limit)
    try:
        scored = scored_cases(args.oracle)
        fixtures = load_fixtures(args.fixtures, scored)
        prompts = load_prompts(args.prompts, scored)
        return score(args.oracle, replay(args, fixtures, prompts), args.work)
    except Rejected as err:
        print(f"replay: the candidate is wrong: {err}", file=sys.stderr)
        return REJECTED
    except Incomplete as err:
        print(f"replay: incomplete, no decision: {err}", file=sys.stderr)
        return INCOMPLETE


def main(argv=None):
    argv = sys.argv[1:] if argv is None else argv
    # Suppress diagnostics before parsing, including argparse errors, warnings,
    # Git and the scorer. No exception from the private input reaches the log.
    if "--split=holdout" not in argv and not any(
        a == "--split" and b == "holdout" for a, b in zip(argv, argv[1:])
    ):
        return run(argv)
    with (
        open(os.devnull, "w") as sink,
        contextlib.redirect_stdout(sink),
        contextlib.redirect_stderr(sink),
    ):
        try:
            result = run(argv)
        except (Exception, SystemExit):
            result = INCOMPLETE
    status = {PASSED: "passed", REJECTED: "rejected", INCOMPLETE: "incomplete"}
    print(f"holdout {status[result]}")
    return result


if __name__ == "__main__":
    sys.exit(main())
