#!/usr/bin/env python3
"""Print the digest of the pr-checks profile: one SHA-256 of the files that
ci_profile_files.txt names (candidate_ci_v1, docs/rfc-005-fast-event-driven-pr-review.md).

The digest covers each path and its bytes in path order, so it does not depend on
the order of the list, on the clock or on the machine. CIProfileDigest in
projects/factory/v2/worker/review/candidate_ci.go gives the same value, and both
tests hold the same example.
"""

import hashlib
from pathlib import Path, PurePosixPath
import sys

PROFILE_LIST = "bazel/tools/ci/ci_profile_files.txt"


def profile_files(root):
    """Return the paths of the list. Raise ValueError if the list is not valid."""
    lines = (Path(root) / PROFILE_LIST).read_text(encoding="utf-8").splitlines()
    paths = [line.strip() for line in lines]
    paths = [path for path in paths if path and not path.startswith("#")]
    for path in paths:
        parts = PurePosixPath(path).parts
        if path.startswith("/") or ".." in parts or str(PurePosixPath(path)) != path:
            raise ValueError(f"{PROFILE_LIST}: {path!r} is not a repository path")
    if len(set(paths)) != len(paths):
        raise ValueError(f"{PROFILE_LIST}: a path is there two times")
    if PROFILE_LIST not in paths:
        raise ValueError(f"{PROFILE_LIST} must name itself")
    return paths


def profile_digest(root):
    """Hash the path and the bytes of each file. A missing file is an error."""
    digest = hashlib.sha256()
    for path in sorted(profile_files(root), key=lambda path: path.encode()):
        digest.update(path.encode() + b"\0")
        digest.update((Path(root) / path).read_bytes() + b"\0")
    return digest.hexdigest()


def main(argv):
    if len(argv) > 2:
        print("usage: ci_profile_digest.py [repository root]", file=sys.stderr)
        return 2
    root = argv[1] if len(argv) == 2 else Path(__file__).resolve().parents[3]
    try:
        print(profile_digest(root))
    except (OSError, ValueError) as error:
        print(f"error: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
