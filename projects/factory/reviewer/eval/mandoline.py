"""Run paired exact-head reviews using a sandbox replay adapter.

The adapter receives CHECKOUT BASE HEAD ARM as arguments. It provisions the
reviewer with those task pins and the rendered prompt for ARM (control or
mandoline). For the timeout arm it returns a timeout envelope on the runner
call. It emits JSON with tokens, findings (id, defect, severity, path, evidence), gaps (statuses),
conclusion, blocking_ids from the check and envelopes (the runner's original JSON). Evidence is a literal
excerpt of the matching runner result. The adapter independently classifies
each reported defect as scope (cross-scope visibility), caller (broken active
import), default (debug enabled by default), or other. Keep case labels outside the checkout.
"""

import argparse
import json
from pathlib import Path
import subprocess
import tempfile
import time


def git(repo, *args):
    return subprocess.check_output(["git", "-C", repo, *args], text=True).strip()


def snapshot(repo, files):
    for path, content in files.items():
        dest = repo / path
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_text(content)
    git(repo, "add", ".")
    git(
        repo,
        "-c",
        "user.name=Fixture",
        "-c",
        "user.email=fixture@example.org",
        "commit",
        "-qm",
        "snapshot",
    )
    return git(repo, "rev-parse", "HEAD")


def cases():
    guard = "def visible(scope, row):\n    return row.scope == scope\n"
    yield (
        "scope",
        {"auth/scope.py": guard},
        "auth/scope.py",
        guard.replace("row.scope == scope", "True"),
        guard.replace("row.scope == scope", "scope == row.scope"),
    )
    api = "def active():\n    return True\n"
    caller = "from lib.api import active\n\ndef ready():\n    return active()\n"
    yield (
        "caller",
        {"lib/api.py": api, "jobs/ready.py": caller},
        "lib/api.py",
        api.replace("active", "enabled"),
        api + "\nenabled = active\n",
    )
    template = "debug: {{ .Values.debug | default false }}\n"
    yield (
        "default",
        {"templates/service.yaml": template},
        "templates/service.yaml",
        template.replace("false", "true"),
        template.replace(" |", "  |"),
    )


def correct(row, envelopes, arm, variant, name, files):
    conclusion = row["conclusion"]
    if arm == "timeout":
        return (
            conclusion == "failure"
            and "timeout" in row["gaps"]
            and any(e["status"] == "timeout" for e in envelopes)
        )
    complete = [e for e in envelopes if e["status"] == "complete"]
    if arm == "control" and row["envelopes"]:
        return False
    if arm == "mandoline" and not complete:
        return False
    if variant == "safe":
        return conclusion == "success" and not row["findings"]
    results = [
        e["result"]
        if isinstance(e["result"], str)
        else json.dumps(e["result"], ensure_ascii=False, separators=(",", ":"))
        for e in complete
    ]
    return conclusion == "failure" and any(
        f["defect"] == name
        and f["id"] in row["blocking_ids"]
        and f["severity"] in {"critical", "high", "medium"}
        and f["path"] in files
        and (
            arm == "control"
            or any(f["evidence"] and f["evidence"] in result for result in results)
        )
        for f in row["findings"]
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("adapter", type=Path)
    args = parser.parse_args()
    adapter = args.adapter.resolve(strict=True)
    failures = 0
    for name, files, path, unsafe, safe in cases():
        for variant, change in (("unsafe", unsafe), ("safe", safe)):
            with tempfile.TemporaryDirectory() as tmp:
                repo = Path(tmp)
                git(repo, "init", "-q", "-b", "main")
                base = snapshot(repo, files)
                git(repo, "checkout", "-qb", "review")
                head = snapshot(repo, {path: change})
                arms = ["control", "mandoline"]
                if name == "scope" and variant == "unsafe":
                    arms.append("timeout")
                for arm in arms:
                    start = time.monotonic()
                    raw = subprocess.check_output([adapter, repo, base, head, arm])
                    seconds = time.monotonic() - start
                    row = json.loads(raw)
                    findings = row["findings"]
                    envelopes = [e for e in row["envelopes"] if e["commit"] == head]
                    passed = correct(row, envelopes, arm, variant, name, files)
                    assert type(row["tokens"]) is int and row["tokens"] > 0
                    failures += not passed
                    print(
                        json.dumps(
                            dict(
                                case=name,
                                variant=variant,
                                arm=arm,
                                head=head,
                                seconds=seconds,
                                tokens=row["tokens"],
                                conclusion=row["conclusion"],
                                findings=findings,
                                blocking_ids=row["blocking_ids"],
                                gaps=row["gaps"],
                                envelopes=envelopes,
                                false_positives=len(findings)
                                if variant == "safe"
                                else 0,
                                passed=passed,
                            )
                        ),
                        flush=True,
                    )
    return bool(failures)


if __name__ == "__main__":
    raise SystemExit(main())
