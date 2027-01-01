"""Check model coverage records against the checkout."""

import json
from pathlib import Path
import re
import subprocess


def check(root):
    entries = json.loads((root / "projects/state-machines.json").read_text())
    if not isinstance(entries, list) or not entries:
        raise ValueError("The registry must be a nonempty list")
    names = set()
    registered = set()
    for entry in entries:
        name = entry["name"]
        owners = entry["owner_paths"]
        if not name or name in names or not owners:
            raise ValueError(f"Invalid registry entry: {name}")
        names.add(name)
        for path in owners:
            if not path.startswith("projects/"):
                raise ValueError(f"{name}: invalid owner path {path}")
        spec, simulation = entry["spec"], entry["simulation"]
        if isinstance(simulation, list):
            if not simulation:
                raise ValueError(f"{name}: empty simulation list")
            simulations = simulation
        else:
            simulations = [] if simulation is None else [simulation]
        if (spec is None or not simulations) and not re.fullmatch(
            r"https://factory-plan\.jomcgi\.dev/factory/issue/HOME-[1-9]\d*",
            entry.get("ticket", ""),
        ):
            raise ValueError(f"{name}: missing model ticket")
        artifacts = ([] if spec is None else [spec]) + simulations
        for path in owners + artifacts:
            if not isinstance(path, str):
                raise ValueError(f"{name}: invalid registry path {path}")
            target = root / path
            if (
                not path
                or Path(path).is_absolute()
                or ".." in Path(path).parts
                or not target.exists()
                or (path in artifacts and not target.is_file())
            ):
                raise ValueError(f"{name}: invalid registry path {path}")
        registered.update(artifacts)
    for path in sorted(model_files(root) - registered):
        raise ValueError(f"Model {path} has no registry entry")


MODELS = ("projects/**/*.tla", "projects/**/*_replay_test.go")


def model_files(root):
    """List spec and replay files, from git when root is a checkout."""
    try:
        listed = subprocess.run(
            ["git", "ls-files", "-z", "--", *MODELS],
            cwd=root,
            check=True,
            capture_output=True,
        ).stdout
        return {p for p in listed.decode().split("\0") if p}
    except (OSError, subprocess.CalledProcessError):
        return {
            str(path.relative_to(root))
            for pattern in MODELS
            for path in root.glob(pattern)
        }


if __name__ == "__main__":
    check(Path.cwd())
