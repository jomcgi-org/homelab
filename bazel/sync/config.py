"""Load and validate root bazel.toml configuration."""

from __future__ import annotations

import ast
import re
from dataclasses import dataclass
from pathlib import Path, PurePosixPath
from typing import Any

try:
    import tomllib as _tomllib
except ModuleNotFoundError:  # Python < 3.11 (e.g. BuildBuddy default runner image)
    _tomllib = None

DEFAULT_CONFIG_FILE = "bazel.toml"
DEFAULT_GENERATED_MODULE = "bazel/generated.MODULE.bazel"
BUILD_FILENAMES = frozenset({"BUILD", "BUILD.bazel"})

_ALLOWED_TOP_LEVEL_KEYS = frozenset({"sync", "apko_locks"})
_ALLOWED_SYNC_KEYS = frozenset({"generated_module", "allow_manual_build_files"})
_REPO_NAME_RE = re.compile(r"^[A-Za-z][A-Za-z0-9_.-]*$")


class ConfigError(ValueError):
    """Raised when bazel.toml is missing or invalid."""


@dataclass(frozen=True)
class SyncConfig:
    """Validated settings loaded from bazel.toml."""

    generated_module: str
    allow_manual_build_files: tuple[str, ...]
    apko_locks: dict[str, str]


def _normalize_relpath(raw: object, *, field: str) -> str:
    if not isinstance(raw, str) or not raw.strip():
        raise ConfigError(f"{field}: expected a non-empty relative path string")
    if "\\" in raw:
        raise ConfigError(f"{field}: backslashes are not allowed in path {raw!r}")
    if raw.startswith("/"):
        raise ConfigError(f"{field}: path must be relative, got {raw!r}")
    pure = PurePosixPath(raw)
    if pure.parts in ((), (".",)) or ".." in pure.parts:
        raise ConfigError(f"{field}: invalid relative path {raw!r}")
    return pure.as_posix()


def _strip_toml_comment(line: str) -> str:
    """Strip an unquoted `# ...` comment from a single TOML line."""
    in_double = False
    in_single = False
    escaped = False
    for idx, ch in enumerate(line):
        if escaped:
            escaped = False
            continue
        if in_double:
            if ch == "\\":
                escaped = True
            elif ch == '"':
                in_double = False
            continue
        if in_single:
            if ch == "'":
                in_single = False
            continue
        if ch == '"':
            in_double = True
        elif ch == "'":
            in_single = True
        elif ch == "#":
            return line[:idx]
    return line


def _parse_toml_value(raw: str) -> Any:
    """Parse a TOML scalar or array literal (strings, bools, ints, lists)."""
    text = raw.strip()
    if text == "true":
        return True
    if text == "false":
        return False
    if text.startswith("'") and text.endswith("'") and len(text) >= 2:
        return text[1:-1]
    if text.startswith('"') or text.startswith("["):
        try:
            # Replace bare TOML booleans inside arrays when needed.
            return ast.literal_eval(text)
        except (SyntaxError, ValueError) as exc:
            raise ConfigError(f"invalid TOML value: {text!r}") from exc
    if re.fullmatch(r"[+-]?[0-9]+", text):
        return int(text)
    raise ConfigError(f"unsupported TOML value: {text!r}")


def _parse_toml_fallback(text: str) -> dict[str, Any]:
    """Minimal pure-Python TOML parser for Python < 3.11 hosts without tomllib."""
    root: dict[str, Any] = {}
    current: dict[str, Any] = root
    lines = text.splitlines()
    idx = 0
    while idx < len(lines):
        line = _strip_toml_comment(lines[idx]).strip()
        idx += 1
        if not line:
            continue
        if line.startswith("[") and line.endswith("]") and not line.startswith("[["):
            section = line[1:-1].strip()
            if not section:
                raise ConfigError("empty TOML table header")
            target = root
            for part in section.split("."):
                key = part.strip().strip('"').strip("'")
                if key not in target:
                    target[key] = {}
                elif not isinstance(target[key], dict):
                    raise ConfigError(f"table {section!r} collides with non-table key")
                target = target[key]
            current = target
            continue
        if "=" not in line:
            raise ConfigError(f"expected key = value near line {idx}: {line!r}")
        raw_key, raw_val = line.split("=", 1)
        key = raw_key.strip().strip('"').strip("'")
        val_text = raw_val.strip()
        if val_text.startswith("["):
            bracket_depth = 0
            in_double = False
            in_single = False
            escaped = False
            chunks = [val_text]
            while True:
                for ch in chunks[-1]:
                    if escaped:
                        escaped = False
                        continue
                    if in_double:
                        if ch == "\\":
                            escaped = True
                        elif ch == '"':
                            in_double = False
                        continue
                    if in_single:
                        if ch == "'":
                            in_single = False
                        continue
                    if ch == '"':
                        in_double = True
                    elif ch == "'":
                        in_single = True
                    elif ch == "[":
                        bracket_depth += 1
                    elif ch == "]":
                        bracket_depth -= 1
                if bracket_depth <= 0:
                    break
                if idx >= len(lines):
                    raise ConfigError(f"unterminated array for key {key!r}")
                chunks.append(_strip_toml_comment(lines[idx]).strip())
                idx += 1
            val_text = " ".join(c for c in chunks if c)
        if key in current:
            raise ConfigError(f"duplicate TOML key: {key!r}")
        current[key] = _parse_toml_value(val_text)
    return root


def parse_toml(raw_text: str) -> dict[str, Any]:
    """Parse TOML using stdlib tomllib when available, else the fallback parser."""
    if _tomllib is not None:
        return _tomllib.loads(raw_text)
    return _parse_toml_fallback(raw_text)


def load_config(workspace: Path, config_path: Path | None = None) -> SyncConfig:
    """Parse and validate bazel.toml from the workspace root."""
    path = config_path if config_path is not None else workspace / DEFAULT_CONFIG_FILE
    if not path.is_file():
        raise ConfigError(f"config file not found: {path}")

    decode_errors: tuple[type[Exception], ...] = (OSError, ConfigError)
    if _tomllib is not None:
        decode_errors = (*decode_errors, _tomllib.TOMLDecodeError)

    try:
        raw_text = path.read_text(encoding="utf-8")
        data = parse_toml(raw_text)
    except decode_errors as exc:
        raise ConfigError(f"failed to parse {path}: {exc}") from exc

    unknown_top = sorted(set(data) - _ALLOWED_TOP_LEVEL_KEYS)
    if unknown_top:
        raise ConfigError(f"unknown top-level keys in {path}: {', '.join(unknown_top)}")

    sync_section = data.get("sync", {})
    if not isinstance(sync_section, dict):
        raise ConfigError(f"[sync] in {path} must be a table")

    unknown_sync = sorted(set(sync_section) - _ALLOWED_SYNC_KEYS)
    if unknown_sync:
        raise ConfigError(f"unknown [sync] keys in {path}: {', '.join(unknown_sync)}")

    generated_module = _normalize_relpath(
        sync_section.get("generated_module", DEFAULT_GENERATED_MODULE),
        field="sync.generated_module",
    )

    raw_allowlist = sync_section.get("allow_manual_build_files", [])
    if not isinstance(raw_allowlist, list):
        raise ConfigError("sync.allow_manual_build_files must be a list of strings")

    allowlist_seen: set[str] = set()
    allowlist: list[str] = []
    for index, entry in enumerate(raw_allowlist):
        rel = _normalize_relpath(
            entry,
            field=f"sync.allow_manual_build_files[{index}]",
        )
        if PurePosixPath(rel).name not in BUILD_FILENAMES:
            raise ConfigError(
                f"sync.allow_manual_build_files[{index}]: "
                f"expected a BUILD or BUILD.bazel path, got {rel!r}"
            )
        if rel in allowlist_seen:
            raise ConfigError(f"sync.allow_manual_build_files: duplicate entry {rel!r}")
        allowlist_seen.add(rel)
        allowlist.append(rel)

    raw_locks = data.get("apko_locks", {})
    if not isinstance(raw_locks, dict):
        raise ConfigError(f"[apko_locks] in {path} must be a table")

    apko_locks: dict[str, str] = {}
    for repo_name in sorted(raw_locks):
        lock_label = raw_locks[repo_name]
        if not isinstance(repo_name, str) or not _REPO_NAME_RE.match(repo_name):
            raise ConfigError(f"apko_locks: invalid repo name {repo_name!r}")
        if not isinstance(lock_label, str) or not lock_label.startswith(("//", "@")):
            raise ConfigError(
                f"apko_locks.{repo_name}: expected a Bazel label, got {lock_label!r}"
            )
        apko_locks[repo_name] = lock_label

    return SyncConfig(
        generated_module=generated_module,
        allow_manual_build_files=tuple(sorted(allowlist)),
        apko_locks=apko_locks,
    )
