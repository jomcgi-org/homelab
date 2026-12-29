"""Delete external repositories that the module graph no longer defines.

Usage: prune_external.py <output_base> <repos.jsonl>

repos.jsonl is the output of
`bazel mod show_repo --all_repos --output=streamed_jsonproto`: every module
repository and every repository that a module extension generates, by canonical
name. The lockfiles do not have the full set, because Bazel records no
repository of a `use_repo_rule` in them.

This repository sets --noexperimental_check_external_repository_files, so a
warm server does not see a deletion: a build that needs a deleted repository
reads missing files. The script therefore deletes nothing unless the list is
complete and plausible. It always exits 0, because an unpruned snapshot works.
"""

from __future__ import annotations

import json
import os
import shutil
import sys
from pathlib import Path

MIN_ACTIVE_REPOS = 10
# A bad list looks like a large cleanup. The weekly rebase does a real one.
MAX_DEAD_RATIO = 0.5


def active_repos(repos_file: Path) -> set[str]:
    """Return the canonical names in the list. Raise ValueError on a bad list."""
    names = set()
    with repos_file.open(encoding="utf-8") as lines:
        for number, line in enumerate(lines, 1):
            try:
                name = json.loads(line)["canonicalName"]
            except (ValueError, KeyError, TypeError) as exc:
                raise ValueError(f"line {number} has no canonicalName") from exc
            if not isinstance(name, str) or not name:
                raise ValueError(f"line {number} has a bad canonicalName")
            names.add(name)
    if len(names) < MIN_ACTIVE_REPOS:
        raise ValueError(f"only {len(names)} active repositories")
    return names


def dead_repos(external: Path, active: set[str]) -> list[str]:
    """Return the names in external/ that the list does not have."""
    names = set()
    for entry in os.listdir(external):
        if entry.startswith("@"):
            entry = entry[1:].removesuffix(".marker")
        # Each canonical name that Bzlmod makes has a "+". The names without
        # one are built in: bazel_tools, platforms, local_config_*, _main.
        if "+" in entry and not entry.startswith("."):
            names.add(entry)
    dead = sorted(names - active)
    if len(dead) > MAX_DEAD_RATIO * len(names):
        raise ValueError(f"{len(dead)} of {len(names)} repositories look dead")
    return dead


def disk_usage(path: Path) -> int:
    """Return the allocated bytes of a tree. Do not follow symlinks."""
    total = path.lstat().st_blocks * 512
    if path.is_dir() and not path.is_symlink():
        for root, dirs, files in os.walk(path):
            for name in dirs + files:
                total += os.lstat(os.path.join(root, name)).st_blocks * 512
    return total


def delete(external: Path, name: str) -> int:
    """Delete one repository and return the bytes reclaimed."""
    # The marker goes first. Bazel fetches a directory without a marker again,
    # but it trusts a marker without a directory.
    (external / f"@{name}.marker").unlink(missing_ok=True)
    path = external / name
    if not os.path.lexists(path):
        return 0
    size = disk_usage(path)
    if path.is_dir() and not path.is_symlink():
        shutil.rmtree(path)
    else:
        path.unlink()
    return size


def main(argv: list[str]) -> int:
    external = Path(argv[1]) / "external"
    try:
        dead = dead_repos(external, active_repos(Path(argv[2])))
    except (OSError, ValueError) as exc:
        print(f"bazel-warm: WARNING: external prune skipped: {exc}", file=sys.stderr)
        return 0
    count = size = 0
    for name in dead:
        try:
            size += delete(external, name)
            count += 1
        except OSError as exc:
            print(f"bazel-warm: WARNING: cannot prune {name}: {exc}", file=sys.stderr)
    print(
        f"bazel-warm: pruned {count} dead external repos, "
        f"reclaimed {size} bytes ({size / 2**20:.1f} MiB)"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
