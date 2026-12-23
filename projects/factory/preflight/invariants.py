"""Strict reader for the INVARIANTS.yaml shape, with no YAML dependency.

The tools run in agent sandboxes that have only the Python standard library.
This parser accepts the shape that docs/templates/INVARIANTS.yaml describes
and raises ParseError on anything else. invariants_test.py compares it with
PyYAML on the INVARIANTS.yaml files that the test target lists as data.
"""

from __future__ import annotations

import json
import os
import re
from dataclasses import dataclass
from pathlib import Path

STATES = ("live", "unproven", "designed", "retired")
FIELDS = ("id", "statement", "mechanism", "test", "state")
SKIP_DIRS = {".git", "node_modules", "bazel-bin", "bazel-out", "bazel-testlogs"}
TEMPLATE = "docs/templates/INVARIANTS.yaml"

_ITEM = re.compile(r"^( *)- id:(.*)$")
_KEY = re.compile(r"^( *)([a-z_]+):(.*)$")
_ENTRY = re.compile(r"^( *)- (.+)$")


class ParseError(ValueError):
    pass


@dataclass(frozen=True)
class Row:
    id: str
    statement: str
    mechanism: tuple[str, ...]
    state: str
    test: str | None = None


def _scalar(text: str, where: str) -> str:
    text = text.strip()
    if len(text) >= 2 and text[0] == text[-1] == "'":
        inner = text[1:-1]
        if "'" in inner.replace("''", ""):
            raise ParseError(f"{where}: unbalanced single quote")
        return inner.replace("''", "'")
    if len(text) >= 2 and text[0] == text[-1] == '"':
        try:
            value = json.loads(text)
        except ValueError as error:
            raise ParseError(f"{where}: unsupported double-quoted scalar") from error
        if not isinstance(value, str):
            raise ParseError(f"{where}: expected a string")
        return value
    if not text or text[0] in "'\"[]{}&*!|>%@`#,?-" or " #" in text or ": " in text:
        raise ParseError(f"{where}: unsupported scalar {text!r}")
    if text.endswith(":"):
        raise ParseError(f"{where}: unsupported scalar {text!r}")
    return text


def parse(text: str, source: str = "INVARIANTS.yaml") -> list[Row]:
    """Parse one INVARIANTS.yaml document into rows."""
    lines = []
    for number, raw in enumerate(text.splitlines(), 1):
        if "\t" in raw:
            raise ParseError(f"{source}:{number}: tab character")
        if raw.strip() and not raw.lstrip().startswith("#"):
            lines.append((number, raw.rstrip()))
    if not lines or lines[0][1] not in ("invariants:", "invariants: []"):
        raise ParseError(f"{source}: expected a top-level invariants list")
    if lines[0][1] == "invariants: []":
        if len(lines) > 1:
            raise ParseError(f"{source}:{lines[1][0]}: content after an empty list")
        return []

    rows: list[Row] = []
    seen: set[str] = set()
    index = 1
    item_indent = None
    while index < len(lines):
        number, line = lines[index]
        item = _ITEM.match(line)
        if not item or (item_indent is not None and len(item[1]) != item_indent):
            raise ParseError(
                f"{source}:{number}: expected a row that starts with '- id:'"
            )
        item_indent = len(item[1])
        key_indent = item_indent + 2
        fields: dict[str, object] = {}
        key, value = "id", item[2]
        index += 1
        while True:
            where = f"{source}:{number}: {key}"
            if key in fields or key not in FIELDS:
                raise ParseError(f"{where}: unknown or repeated field")
            if key == "mechanism":
                entries: list[str] = []
                if value.strip() == "[]":
                    pass
                elif value.strip():
                    raise ParseError(f"{where}: expected a list")
                else:
                    while index < len(lines):
                        entry = _ENTRY.match(lines[index][1])
                        if not entry or len(entry[1]) <= item_indent:
                            break
                        entries.append(
                            _scalar(entry[2], f"{source}:{lines[index][0]}: mechanism")
                        )
                        index += 1
                fields[key] = tuple(entries)
            else:
                parts = [value.strip()]
                while index < len(lines):
                    following = lines[index][1]
                    if len(following) - len(following.lstrip()) <= key_indent:
                        break
                    parts.append(following.strip())
                    index += 1
                fields[key] = _scalar(" ".join(p for p in parts if p), where)
            if index >= len(lines):
                break
            number, line = lines[index]
            match = _KEY.match(line)
            if not match or len(match[1]) != key_indent:
                break
            key, value = match[2], match[3]
            index += 1

        missing = {"id", "statement", "mechanism", "state"} - fields.keys()
        if missing:
            raise ParseError(
                f"{source}: row {fields.get('id')!r} lacks {sorted(missing)}"
            )
        row = Row(
            id=str(fields["id"]),
            statement=str(fields["statement"]),
            mechanism=fields["mechanism"],  # type: ignore[arg-type]
            state=str(fields["state"]),
            test=fields.get("test"),  # type: ignore[arg-type]
        )
        if not re.fullmatch(r"[A-Za-z][A-Za-z0-9-]*-[0-9]+", row.id):
            raise ParseError(f"{source}: invalid id {row.id!r}")
        if row.id in seen:
            raise ParseError(f"{source}: duplicate id {row.id}")
        if row.state not in STATES:
            raise ParseError(f"{source}: {row.id}: unknown state {row.state!r}")
        seen.add(row.id)
        rows.append(row)
    return rows


def repo_path(root: Path, path: str) -> str:
    """The path of a file in the repository, for each way to name the file.

    Coverage and package lists hold these paths. Another name of a covered file,
    such as `./a.go` or a link to it, would read as an uncovered file.
    """
    relative = os.path.relpath((root / path).resolve(), root.resolve())
    if relative == os.pardir or relative.startswith(os.pardir + os.sep):
        raise ValueError(f"{path} is outside the repository {root}")
    return relative


def find_files(root: Path, name: str) -> list[str]:
    """Repository paths of every file called `name`, sorted."""
    found = []
    for directory, subdirs, files in os.walk(root):
        subdirs[:] = sorted(d for d in subdirs if d not in SKIP_DIRS)
        if name in files:
            found.append((Path(directory) / name).relative_to(root).as_posix())
    return sorted(found)


def live_mechanisms(root: Path) -> dict[str, str]:
    """Map each mechanism path of a `live` row to "invariant:<id>"."""
    covered: dict[str, str] = {}
    for path in find_files(root, "INVARIANTS.yaml"):
        if path == TEMPLATE:
            continue
        for row in parse((root / path).read_text(encoding="utf-8"), path):
            if row.state == "live":
                for mechanism in row.mechanism:
                    covered.setdefault(mechanism.rstrip("/"), "invariant:" + row.id)
    return covered


def nearest(root: Path, start: Path, name: str) -> str | None:
    """The closest file called `name` in `start` or a parent, inside `root`."""
    root = root.resolve()
    directory = (root / start).resolve()
    while directory == root or root in directory.parents:
        if (directory / name).is_file():
            return (directory / name).relative_to(root).as_posix()
        if directory == root:
            break
        directory = directory.parent
    return None
