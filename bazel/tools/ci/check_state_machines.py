"""Check model coverage records against the checkout."""

import json
from pathlib import Path
import re


def check(root):
    entries = json.loads((root / "projects/state-machines.json").read_text())
    if not isinstance(entries, list) or not entries:
        raise ValueError("The registry must be a nonempty list")
    names = set()
    for entry in entries:
        name = entry["name"]
        owners = entry["owner_paths"]
        if not name or name in names or not owners:
            raise ValueError(f"Invalid registry entry: {name}")
        names.add(name)
        for path in owners:
            if not path.startswith("projects/"):
                raise ValueError(f"{name}: invalid owner path {path}")
        artifacts = [entry["spec"], entry["simulation"]]
        if not all(artifacts) and not re.fullmatch(
            r"https://factory-plan\.jomcgi\.dev/factory/issue/HOME-[1-9]\d*",
            entry.get("ticket", ""),
        ):
            raise ValueError(f"{name}: missing model ticket")
        for path in owners + [p for p in artifacts if p is not None]:
            target = root / path
            if (
                not path
                or Path(path).is_absolute()
                or ".." in Path(path).parts
                or not target.exists()
                or (path in artifacts and not target.is_file())
            ):
                raise ValueError(f"{name}: invalid registry path {path}")


if __name__ == "__main__":
    check(Path.cwd())
