"""Parse `tla-manifest.toml`: the map from a TLA+ spec to the code it models.

The manifest sits beside the spec. Each anchor ties one TLA+ action, or one
assumption ID from the spec's README, to a symbol in a source file:

    spec = "work_item_delivery.tla"

    [[anchor]]
    name = "AuthorDone"       # TLA+ action, or assumption ID
    kind = "action"           # or "assumption"
    file = "projects/factory/v2/worker/author/activities.go"  # repo-relative
    symbol = "AuthorApplyActivities.InspectAuthorTurn"         # Type.Method or function

One name can have several anchors. The parser is strict: an unknown key, a
missing key or a wrong type is an error. `lint_spec.py` checks the anchors
against the files.
"""

from __future__ import annotations

import pathlib
import re
import tomllib
from dataclasses import dataclass

KINDS = ("action", "assumption")
FILENAME = "tla-manifest.toml"

_TOP_KEYS = {"spec", "anchor"}
_ANCHOR_KEYS = {"name", "kind", "file", "symbol"}
_SYMBOL = re.compile(r"^[A-Za-z_]\w*(\.[A-Za-z_]\w*)?$")


class ManifestError(ValueError):
    """The manifest does not follow the schema."""


@dataclass(frozen=True)
class Anchor:
    name: str
    kind: str
    file: str
    symbol: str


@dataclass(frozen=True)
class Manifest:
    spec: str
    anchors: tuple[Anchor, ...]

    def files(self) -> list[str]:
        """Anchored files, in first-use order, without repeats."""
        return list(dict.fromkeys(anchor.file for anchor in self.anchors))


def _text(table: dict, key: str, where: str) -> str:
    value = table.get(key)
    if not isinstance(value, str) or not value.strip():
        raise ManifestError(f"{where}: `{key}` must be a non-empty string")
    return value


def _anchor(table: object, index: int) -> Anchor:
    where = f"anchor {index}"
    if not isinstance(table, dict):
        raise ManifestError(f"{where}: must be a table")
    unknown = sorted(set(table) - _ANCHOR_KEYS)
    if unknown:
        raise ManifestError(f"{where}: unknown key {', '.join(unknown)}")
    name = _text(table, "name", where)
    kind = _text(table, "kind", where)
    file = _text(table, "file", where)
    symbol = _text(table, "symbol", where)
    if kind not in KINDS:
        raise ManifestError(f"{where}: `kind` must be one of {', '.join(KINDS)}")
    path = pathlib.PurePosixPath(file)
    if path.is_absolute() or ".." in path.parts or "\\" in file:
        raise ManifestError(f"{where}: `file` must be a repo-relative path")
    if not _SYMBOL.match(symbol):
        raise ManifestError(f"{where}: `symbol` must be `Name` or `Type.Name`")
    return Anchor(name=name, kind=kind, file=file, symbol=symbol)


def parse(text: str) -> Manifest:
    """Parse manifest text. Raises ManifestError on any schema fault."""
    try:
        data = tomllib.loads(text)
    except tomllib.TOMLDecodeError as error:
        raise ManifestError(f"invalid TOML: {error}") from error
    unknown = sorted(set(data) - _TOP_KEYS)
    if unknown:
        raise ManifestError(f"unknown key {', '.join(unknown)}")
    spec = _text(data, "spec", "manifest")
    if not spec.endswith(".tla") or "/" in spec:
        raise ManifestError("`spec` must be the file name of a .tla module")
    tables = data.get("anchor")
    if not isinstance(tables, list) or not tables:
        raise ManifestError("the manifest needs at least one [[anchor]]")
    anchors = tuple(_anchor(table, index) for index, table in enumerate(tables, 1))
    if len(set(anchors)) != len(anchors):
        raise ManifestError("the manifest repeats an anchor")
    return Manifest(spec=spec, anchors=anchors)


def load(path: str | pathlib.Path) -> Manifest:
    """Read and parse a manifest file."""
    return parse(pathlib.Path(path).read_text(encoding="utf-8"))
