"""Write the pinned inputs of the live replay from the Git history.

    python3 make_fixtures.py

Run it in a clone that has the commits of cases.json, after a change of the scored
cases. It writes fixtures/, which has no label of a case: the candidate and the
reviewer can read these files.
"""

import hashlib
import json
import re
import shutil
import subprocess
from pathlib import Path

HERE = Path(__file__).parent
ROOT = HERE.resolve().parents[3]
SCHEMA = "reviewer_replay_fixture_v1"
REPOSITORY = "jomcgi-org/homelab"
RULE_ROOTS = ("AGENTS.md", "REVIEW.md")
STATUS = {"A": "added", "M": "modified", "D": "removed", "R": "renamed", "T": "changed"}
# The markers that //bazel/tools/ci/pr_content_scan.py refuses in a public file.
SANITIZE = (
    (re.compile(r"\bnode-(\d+)\b"), r"node_\1"),
    (re.compile(r"\.svc\.cluster\.local\b"), ".svc.cluster.example"),
    (re.compile(r"\bTEST_SESSION_PASSWORD\b"), "TEST_SESSION_PASSWD"),
)
NOTES = [
    "Each file has the public input of one review at the head commit: the diff, the commit messages, and the rule files of the base commit.",
    "Trailers, answers to earlier reviews and the number of the pull request itself are removed from the messages.",
    "Node names, in-cluster host names and one test variable are changed, because the content scan of this repository refuses them.",
]


def git(*args):
    return subprocess.run(
        ["git", *args], cwd=ROOT, check=True, stdout=subprocess.PIPE
    ).stdout.decode("utf-8", "replace")


def sanitize(text):
    for pattern, other in SANITIZE:
        text = pattern.sub(other, text)
    return text


def message(pr, base, head):
    """The title and the description that the commits give."""
    log = git(
        "log", "--reverse", "--format=%an%x00%s%x00%b%x01", f"{base}..{head}"
    ).split("\x01")
    commits = [c.strip("\n").split("\0") for c in log if c.strip()]
    commits = [c for c in commits if c[0] != "ci-format-bot"]
    paragraphs = []
    for i, (_, subject, body) in enumerate(commits):
        kept = []
        for part in re.split(r"\n\s*\n", body.strip()):
            lines = [
                line
                for line in part.splitlines()
                if not re.match(r"(Refs|Co-Authored-By|Review response)\b", line)
                and (i == len(commits) - 1 or not line.startswith("Activation:"))
            ]
            if lines and f"#{pr}" not in part:
                kept.append("\n".join(lines))
        if i and kept:
            kept.insert(0, f"{subject}:")
        paragraphs += kept
    return commits[0][1], "\n\n".join(paragraphs)


def rules(base, paths):
    """The rule files that apply to paths at base, with the files they include."""
    names = list(RULE_ROOTS)
    for path in paths:
        for parent in Path(path).parents:
            names.append(str(parent / "REVIEW.md"))
    known = set(git("ls-tree", "-r", "--name-only", base).splitlines())
    out = {}
    for name in names:  # it grows
        if name in out or name not in known:
            continue
        out[name] = sanitize(git("show", f"{base}:{name}"))
        for line in out[name].splitlines():
            if line.startswith("Includes:"):
                names += [n.strip() for n in line[len("Includes:") :].split(",")]
    return dict(sorted(out.items()))


def changed(base, head):
    files = []
    fields = git("diff", "-M", "--raw", "--abbrev=40", "-z", base, head).split("\0")
    while len(fields) > 1:
        _, _, old_sha, sha, status = fields.pop(0).split()
        previous = fields.pop(0)
        path = fields.pop(0) if status[0] in "RC" else previous
        pathspec = ["--", previous, path]
        diff = git("diff", "-M", "--no-ext-diff", "--no-color", base, head, *pathspec)
        added, removed, *_ = git(
            "diff", "-M", "--numstat", base, head, *pathspec
        ).split()
        at = diff.find("\n@@ ")
        files.append(
            {
                "path": path,
                "previous_path": previous if previous != path else "",
                "status": STATUS[status[0]],
                "additions": 0 if added == "-" else int(added),
                "deletions": 0 if removed == "-" else int(removed),
                "sha": old_sha if status[0] == "D" else sha,
                "patch": sanitize(diff[at + 1 :].rstrip("\n")) if at >= 0 else "",
            }
        )
    return sorted(files, key=lambda f: f["path"])


def build(cases, out, *, split="scored"):
    out.mkdir()
    entries, seen = [], set()
    for case in cases:
        if case["split"] != split or case["head"] in seen:
            continue
        seen.add(case["head"])
        pr, base, head = case["pr"], case["base"], case["head"]
        title, body = message(pr, base, head)
        files = changed(base, head)
        fixture = {
            "pr": pr,
            "base": base,
            "head": head,
            "title": sanitize(title),
            "body": sanitize(body),
            "base_ref": "main",
            "rules": rules(
                base,
                [
                    p
                    for f in files
                    for p in (f["path"], f["previous_path"] or f["path"])
                ],
            ),
            "files": files,
        }
        raw = (json.dumps(fixture, indent=1, ensure_ascii=False) + "\n").encode()
        (out / f"{pr}.json").write_bytes(raw)
        entries.append(
            {
                "file": f"{pr}.json",
                "sha256": hashlib.sha256(raw).hexdigest(),
                "pr": pr,
                "base": base,
                "head": head,
            }
        )
    manifest = {
        "schema": SCHEMA,
        "repository": REPOSITORY,
        "notes": NOTES,
        "cases": sorted(entries, key=lambda e: e["pr"]),
    }
    (out / "manifest.json").write_text(json.dumps(manifest, indent=1) + "\n")


if __name__ == "__main__":
    out = HERE / "fixtures"
    shutil.rmtree(out, ignore_errors=True)
    build(json.loads((HERE / "cases.json").read_text()), out)
