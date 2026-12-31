"""Build the live replay seed's shallow Git bundle from cases.json."""

import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

REPOSITORY = "https://github.com/jomcgi-org/homelab.git"


def build(cases, output, remote=REPOSITORY, *, split="scored"):
    heads = sorted({c["head"] for c in cases if c["split"] == split})
    if not heads or any(not re.fullmatch("[0-9a-f]{40}", h) for h in heads):
        raise ValueError("expected full commit IDs for the replay heads")
    refs = {h: f"refs/heads/replay-{h}" for h in heads}
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    env.update(
        GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull, GIT_TERMINAL_PROMPT="0"
    )
    with tempfile.TemporaryDirectory() as repo:

        def git(*args):
            subprocess.run(["git", *args], cwd=repo, env=env, check=True)

        git("init", "--quiet", "--bare", "--template=")
        # Unpack every object so the bundle cannot reuse deltas or compression
        # from the server's pack. Keep only the selected commits and their trees.
        git(
            "-c",
            "fetch.unpackLimit=2147483647",
            "fetch",
            "--quiet",
            "--no-tags",
            "--depth=1",
            "--no-auto-maintenance",
            "--no-recurse-submodules",
            remote,
            *(f"{h}:{ref}" for h, ref in refs.items()),
        )
        # One thread makes delta selection independent of the builder's CPU count.
        git(
            "-c",
            "pack.threads=1",
            "-c",
            "pack.compression=6",
            "bundle",
            "create",
            "--quiet",
            "--version=2",
            output.resolve(),
            *refs.values(),
        )


if __name__ == "__main__":
    build(json.loads(Path(sys.argv[1]).read_text()), Path(sys.argv[2]))
