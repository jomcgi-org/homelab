"""Fetch trailofbits/skills (CC-BY-SA-4.0) at a pinned commit at run time.

The repository does not vendor the skills. The harness fetches the pinned
commit into a cache and loads the chosen plugins with `--plugin-dir`.
"""

from __future__ import annotations

import os
import shutil
import subprocess
from pathlib import Path

SKILLS_URL = "https://github.com/trailofbits/skills"
SKILLS_COMMIT = "149d7b21f4067765b82e67029730b42d228ef4b4"
PLUGINS = (
    "audit-context-building",
    "differential-review",
    "entry-point-analyzer",
    "fp-check",
    "insecure-defaults",
    "sharp-edges",
    "variant-analysis",
)


def _cache_root() -> Path:
    base = os.environ.get("XDG_CACHE_HOME") or os.path.expanduser("~/.cache")
    return Path(base) / "intsec-harness"


def fetch(dest: str | None = None, commit: str = SKILLS_COMMIT) -> Path:
    """The checkout of ``commit``. Fetches it once if the cache lacks it."""
    root = Path(dest) if dest else _cache_root() / f"trailofbits-skills-{commit}"
    git = ["git", "-C", str(root)]
    if (root / ".git").is_dir():
        have = subprocess.run(
            [*git, "rev-parse", "HEAD"], capture_output=True, text=True, check=False
        ).stdout.strip()
        dirty = subprocess.run(
            [*git, "status", "--porcelain", "--ignored"],
            capture_output=True,
            text=True,
            check=False,
        ).stdout.strip()
        if have == commit and not dirty:
            return root
        # A changed or wrong checkout is not the pinned skills: fetch again.
        shutil.rmtree(root)
    root.mkdir(parents=True, exist_ok=True)
    subprocess.run([*git, "init", "-q"], check=True)
    subprocess.run(
        [*git, "fetch", "-q", "--depth", "1", SKILLS_URL, commit], check=True
    )
    subprocess.run([*git, "checkout", "-q", "--detach", "FETCH_HEAD"], check=True)
    have = subprocess.run(
        [*git, "rev-parse", "HEAD"], check=True, capture_output=True, text=True
    ).stdout.strip()
    if have != commit:
        raise RuntimeError(f"fetched {have}, expected {commit}")
    return root


def plugin_dirs(root: Path) -> list[str]:
    dirs = [root / "plugins" / p for p in PLUGINS]
    missing = [str(d) for d in dirs if not (d / ".claude-plugin").is_dir()]
    if missing:
        raise RuntimeError(f"plugins missing at the pinned commit: {missing}")
    return [str(d) for d in dirs]
