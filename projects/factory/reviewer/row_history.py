"""Exit successfully only if a permanent row ID is absent before a merge."""

import argparse
import fcntl
import hashlib
import json
from pathlib import Path
import os
import re
import subprocess

import yaml


# invariant: HOME-1444-1
class CatalogueLoader(yaml.SafeLoader):
    def construct_mapping(self, node, deep=False):
        mapping = super().construct_mapping(node, deep)
        if len(mapping) != len(node.value):
            raise ValueError("ambiguous catalogue mapping")
        return mapping


def git(*args):
    return subprocess.check_output(["git", "--no-replace-objects", *args])


def first_introduction(merge, row_id):
    if not re.fullmatch("[0-9a-f]{40}", merge):
        raise ValueError("expected a full merge SHA")
    if git("rev-parse", "--is-shallow-repository").strip() != b"false":
        raise ValueError("history is shallow")
    # Enumerate postimages on the first-parent chain, including the root.
    # Disabling rename detection preserves additions under new paths.
    history = git(
        "log",
        "--first-parent",
        "--diff-merges=first-parent",
        "--full-history",
        "--no-renames",
        "--root",
        "--format=",
        "--raw",
        "--no-abbrev",
        "-z",
        merge + "^1",
        "--",
        ":(glob)**/INVARIANTS.yaml",
    )
    fields = history.split(b"\0")
    if fields.pop() or len(fields) % 2:
        raise ValueError("incomplete catalogue history")
    blobs = set()
    for metadata in fields[::2]:
        _, mode, _, blob, _ = metadata.split()
        if mode == b"000000":
            continue
        if mode not in (b"100644", b"100755"):
            raise ValueError("unreadable catalogue mode")
        blobs.add(blob)
    for blob in blobs:
        document = yaml.load(git("cat-file", "blob", blob), Loader=CatalogueLoader)
        rows = document["invariants"]
        if not isinstance(rows, list):
            raise ValueError("invalid catalogue")
        for row in rows:
            if not isinstance(row["id"], str):
                raise ValueError("invalid row ID")
            if row["id"] == row_id:
                return False
    return True


def verify_repository(
    repo, base, merge, row_id, cache_root=Path("/var/cache/row-history")
):
    if not re.fullmatch(r"[A-Za-z0-9_-]+/[A-Za-z0-9_.-]+", repo):
        raise ValueError("invalid repository")
    if not all(re.fullmatch("[0-9a-f]{40}", sha) for sha in (base, merge)):
        raise ValueError("invalid commit")
    cache = cache_root / hashlib.sha256(repo.encode()).hexdigest()
    cache.mkdir(exist_ok=True)
    with (cache / "lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        os.chdir(cache)
        # All cache writers hold this lock, including synchronous Git
        # maintenance. A killed fetch can leave an unfinished pack or ref.
        ref = "refs/row-history/base"
        for partial in (cache / "objects/pack").glob("tmp_*"):
            partial.unlink()
        (cache / (ref + ".lock")).unlink(missing_ok=True)
        receipt = (
            cache
            / hashlib.sha256(json.dumps([base, merge, row_id]).encode()).hexdigest()
        )
        if receipt.exists():
            return True
        git("init", "--bare", "--quiet")
        if subprocess.run(
            ["git", "cat-file", "-e", base + "^{commit}"], stderr=subprocess.DEVNULL
        ).returncode:
            git(
                "-c",
                "gc.autoDetach=false",
                "-c",
                "maintenance.autoDetach=false",
                "fetch",
                "--quiet",
                "--no-tags",
                "https://github.com/" + repo + ".git",
                "+" + base + ":" + ref,
            )
        elif subprocess.run(["git", "show-ref", "--verify", "--quiet", ref]).returncode:
            # Give existing objects a negotiation tip on the first cache hit.
            git("update-ref", ref, base)
        if merge.encode() not in git("rev-list", "--first-parent", base).splitlines():
            return False
        if not first_introduction(merge, row_id):
            return False
        receipt.touch()
        return True


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repository", nargs=2, metavar=("REPO", "BASE"))
    parser.add_argument("merge")
    parser.add_argument("row_id")
    args = parser.parse_args()
    valid = (
        verify_repository(*args.repository, args.merge, args.row_id)
        if args.repository
        else first_introduction(args.merge, args.row_id)
    )
    raise SystemExit(0 if valid else 1)
