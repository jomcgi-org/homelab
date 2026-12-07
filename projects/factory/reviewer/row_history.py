"""Exit successfully only if a permanent row ID is absent before a merge."""

import argparse
import re
import subprocess

import yaml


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
        document = yaml.safe_load(git("cat-file", "blob", blob))
        rows = document["invariants"]
        if not isinstance(rows, list):
            raise ValueError("invalid catalogue")
        for row in rows:
            if not isinstance(row["id"], str):
                raise ValueError("invalid row ID")
            if row["id"] == row_id:
                return False
    return True


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("merge")
    parser.add_argument("row_id")
    args = parser.parse_args()
    raise SystemExit(0 if first_introduction(args.merge, args.row_id) else 1)
