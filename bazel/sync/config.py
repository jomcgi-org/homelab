"""Load and validate root bazel.toml configuration."""

from __future__ import annotations

import ast
import re
from dataclasses import dataclass, field
from pathlib import Path, PurePosixPath
from typing import Any

try:
    import tomllib as _tomllib
except ModuleNotFoundError:  # Python < 3.11 (e.g. BuildBuddy default runner image)
    _tomllib = None

DEFAULT_CONFIG_FILE = "bazel.toml"
DEFAULT_GENERATED_MODULE = "bazel/generated.MODULE.bazel"
BUILD_FILENAMES = frozenset({"BUILD", "BUILD.bazel"})

_ALLOWED_TOP_LEVEL_KEYS = frozenset({"sync", "apko_locks", "go", "python"})
_ALLOWED_SYNC_KEYS = frozenset({"generated_module", "allow_manual_build_files"})
_ALLOWED_GO_KEYS = frozenset({"repo_naming_conventions", "packages"})
_ALLOWED_GO_NAMING_CONVENTIONS = frozenset(
    {"go_default_library", "import", "import_alias"}
)
_ALLOWED_PYTHON_KEYS = frozenset({"exclude_dirs", "packages"})
REPO_NAME_RE = re.compile(r"^[A-Za-z][A-Za-z0-9_.-]*$")
_REPO_NAME_RE = REPO_NAME_RE


class ConfigError(ValueError):
    """Raised when bazel.toml is missing or invalid."""


@dataclass(frozen=True)
class SyncConfig:
    """Validated settings loaded from bazel.toml."""

    generated_module: str
    allow_manual_build_files: tuple[str, ...]
    apko_locks: dict[str, str]
    go_repo_naming_conventions: dict[str, str] = field(default_factory=dict)
    go_packages: dict[str, dict[str, Any]] = field(default_factory=dict)
    python_exclude_dirs: tuple[str, ...] = ()
    python_packages: dict[str, dict[str, Any]] = field(default_factory=dict)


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


def _unquote_toml_key(segment: str) -> str:
    """Decode one bare or quoted TOML key segment."""
    seg = segment.strip()
    if not seg:
        raise ConfigError("empty TOML key segment")
    if seg.startswith('"') and seg.endswith('"') and len(seg) >= 2:
        try:
            decoded = ast.literal_eval(seg)
        except (SyntaxError, ValueError) as exc:
            raise ConfigError(f"invalid quoted TOML key: {seg!r}") from exc
        if not isinstance(decoded, str):
            raise ConfigError(f"invalid quoted TOML key: {seg!r}")
        return decoded
    if seg.startswith("'") and seg.endswith("'") and len(seg) >= 2:
        return seg[1:-1]
    return seg


def _split_toml_key_path(raw: str) -> list[str]:
    """Split a dotted TOML key path while respecting quoted segments."""
    segments: list[str] = []
    buf: list[str] = []
    in_double = False
    in_single = False
    escaped = False
    for ch in raw:
        if escaped:
            buf.append(ch)
            escaped = False
            continue
        if in_double:
            buf.append(ch)
            if ch == "\\":
                escaped = True
            elif ch == '"':
                in_double = False
            continue
        if in_single:
            buf.append(ch)
            if ch == "'":
                in_single = False
            continue
        if ch == '"':
            in_double = True
            buf.append(ch)
        elif ch == "'":
            in_single = True
            buf.append(ch)
        elif ch == ".":
            segments.append(_unquote_toml_key("".join(buf)))
            buf = []
        else:
            buf.append(ch)
    if in_double or in_single:
        raise ConfigError(f"unterminated quoted TOML key: {raw!r}")
    segments.append(_unquote_toml_key("".join(buf)))
    return segments


def _split_toml_key_value(line: str) -> tuple[str, str]:
    """Split `key = value` on the first unquoted `=`."""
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
        elif ch == "=":
            return line[:idx], line[idx + 1 :]
    raise ConfigError(f"expected key = value: {line!r}")


def _split_top_level(text: str, delimiter: str = ",") -> list[str]:
    """Split text on delimiter outside quotes, arrays, and inline tables."""
    parts: list[str] = []
    buf: list[str] = []
    bracket_depth = 0
    brace_depth = 0
    in_double = False
    in_single = False
    escaped = False
    for ch in text:
        if escaped:
            buf.append(ch)
            escaped = False
            continue
        if in_double:
            buf.append(ch)
            if ch == "\\":
                escaped = True
            elif ch == '"':
                in_double = False
            continue
        if in_single:
            buf.append(ch)
            if ch == "'":
                in_single = False
            continue
        if ch == '"':
            in_double = True
            buf.append(ch)
        elif ch == "'":
            in_single = True
            buf.append(ch)
        elif ch == "[":
            bracket_depth += 1
            buf.append(ch)
        elif ch == "]":
            bracket_depth -= 1
            buf.append(ch)
        elif ch == "{":
            brace_depth += 1
            buf.append(ch)
        elif ch == "}":
            brace_depth -= 1
            buf.append(ch)
        elif ch == delimiter and bracket_depth == 0 and brace_depth == 0:
            parts.append("".join(buf))
            buf = []
        else:
            buf.append(ch)
    if in_double or in_single or bracket_depth != 0 or brace_depth != 0:
        raise ConfigError(f"unterminated TOML value: {text!r}")
    parts.append("".join(buf))
    return parts


def _parse_toml_array(text: str) -> list[Any]:
    """Parse a TOML array literal."""
    if not (text.startswith("[") and text.endswith("]")):
        raise ConfigError(f"invalid TOML array: {text!r}")
    inner = text[1:-1].strip()
    if not inner:
        return []
    raw_items = _split_top_level(inner, ",")
    if raw_items and not raw_items[-1].strip():
        raw_items.pop()
    result: list[Any] = []
    for item in raw_items:
        stripped = item.strip()
        if not stripped:
            raise ConfigError(f"empty element in TOML array: {text!r}")
        result.append(_parse_toml_value(stripped))
    return result


def _parse_toml_inline_table(text: str) -> dict[str, Any]:
    """Parse a TOML inline table literal."""
    if not (text.startswith("{") and text.endswith("}")):
        raise ConfigError(f"invalid TOML inline table: {text!r}")
    inner = text[1:-1].strip()
    if not inner:
        return {}
    table: dict[str, Any] = {}
    for entry in _split_top_level(inner, ","):
        stripped = entry.strip()
        if not stripped:
            raise ConfigError(f"empty entry in TOML inline table: {text!r}")
        raw_key, raw_val = _split_toml_key_value(stripped)
        _assign_toml_path(
            table, _split_toml_key_path(raw_key), _parse_toml_value(raw_val)
        )
    return table


def _parse_toml_value(raw: str) -> Any:
    """Parse a TOML scalar, array, or inline table literal."""
    text = raw.strip()
    if text == "true":
        return True
    if text == "false":
        return False
    if text.startswith("'") and text.endswith("'") and len(text) >= 2:
        return text[1:-1]
    if text.startswith('"') and text.endswith('"') and len(text) >= 2:
        try:
            decoded = ast.literal_eval(text)
        except (SyntaxError, ValueError) as exc:
            raise ConfigError(f"invalid TOML string: {text!r}") from exc
        if not isinstance(decoded, str):
            raise ConfigError(f"invalid TOML string: {text!r}")
        return decoded
    if text.startswith("["):
        return _parse_toml_array(text)
    if text.startswith("{"):
        return _parse_toml_inline_table(text)
    if re.fullmatch(r"[+-]?[0-9](?:_?[0-9])*", text):
        return int(text.replace("_", ""))
    raise ConfigError(f"unsupported TOML value: {text!r}")


def _navigate_table_parents(
    root: dict[str, Any],
    parts: list[str],
    *,
    section: str,
) -> dict[str, Any]:
    """Walk intermediate table segments, descending into the latest array-of-tables entry."""
    target = root
    for key in parts:
        if key not in target:
            target[key] = {}
            target = target[key]
        elif isinstance(target[key], dict):
            target = target[key]
        elif (
            isinstance(target[key], list)
            and target[key]
            and isinstance(target[key][-1], dict)
        ):
            target = target[key][-1]
        else:
            raise ConfigError(f"table {section!r} collides with non-table key {key!r}")
    return target


def _assign_toml_path(target: dict[str, Any], parts: list[str], value: Any) -> None:
    """Assign a value at a (possibly dotted) key path inside a table."""
    node = target
    for key in parts[:-1]:
        if key not in node:
            node[key] = {}
        elif not isinstance(node[key], dict):
            raise ConfigError(f"key {key!r} collides with non-table value")
        node = node[key]
    leaf = parts[-1]
    if leaf in node:
        raise ConfigError(f"duplicate TOML key: {leaf!r}")
    node[leaf] = value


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
        if line.startswith("[[") and line.endswith("]]"):
            section = line[2:-2].strip()
            if not section:
                raise ConfigError("empty TOML array-of-tables header")
            parts = _split_toml_key_path(section)
            parent = _navigate_table_parents(root, parts[:-1], section=section)
            leaf = parts[-1]
            if leaf not in parent:
                parent[leaf] = []
            elif not isinstance(parent[leaf], list):
                raise ConfigError(
                    f"array-of-tables {section!r} collides with non-array key"
                )
            entry: dict[str, Any] = {}
            parent[leaf].append(entry)
            current = entry
            continue
        if line.startswith("[") and line.endswith("]"):
            section = line[1:-1].strip()
            if not section:
                raise ConfigError("empty TOML table header")
            parts = _split_toml_key_path(section)
            parent = _navigate_table_parents(root, parts[:-1], section=section)
            leaf = parts[-1]
            if leaf not in parent:
                parent[leaf] = {}
            elif not isinstance(parent[leaf], dict):
                raise ConfigError(f"table {section!r} collides with non-table key")
            current = parent[leaf]
            continue
        raw_key, raw_val = _split_toml_key_value(line)
        key_parts = _split_toml_key_path(raw_key)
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
                    raise ConfigError(f"unterminated array for key {key_parts[-1]!r}")
                chunks.append(_strip_toml_comment(lines[idx]).strip())
                idx += 1
            val_text = " ".join(c for c in chunks if c)
        _assign_toml_path(current, key_parts, _parse_toml_value(val_text))
    return root


def parse_toml(raw_text: str) -> dict[str, Any]:
    """Parse TOML using stdlib tomllib when available, else the fallback parser."""
    if _tomllib is not None:
        try:
            return _tomllib.loads(raw_text)
        except _tomllib.TOMLDecodeError as exc:
            raise ConfigError(str(exc)) from exc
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

    raw_go = data.get("go", {})
    if not isinstance(raw_go, dict):
        raise ConfigError(f"[go] in {path} must be a table")

    unknown_go = sorted(set(raw_go) - _ALLOWED_GO_KEYS)
    if unknown_go:
        raise ConfigError(f"unknown [go] keys in {path}: {', '.join(unknown_go)}")

    raw_naming = raw_go.get("repo_naming_conventions", {})
    if not isinstance(raw_naming, dict):
        raise ConfigError(f"[go.repo_naming_conventions] in {path} must be a table")

    go_repo_naming_conventions: dict[str, str] = {}
    for mod_path in sorted(raw_naming):
        convention = raw_naming[mod_path]
        if not isinstance(mod_path, str) or not mod_path.strip():
            raise ConfigError(
                f"go.repo_naming_conventions: invalid module path {mod_path!r}"
            )
        if (
            not isinstance(convention, str)
            or convention not in _ALLOWED_GO_NAMING_CONVENTIONS
        ):
            raise ConfigError(
                f"go.repo_naming_conventions.{mod_path}: expected one of "
                f"{sorted(_ALLOWED_GO_NAMING_CONVENTIONS)}, got {convention!r}"
            )
        go_repo_naming_conventions[mod_path] = convention

    raw_go_packages = raw_go.get("packages", {})
    if not isinstance(raw_go_packages, dict):
        raise ConfigError(f"[go.packages] in {path} must be a table")
    go_packages: dict[str, dict[str, Any]] = {}
    for pkg_dir in sorted(raw_go_packages):
        pkg_table = raw_go_packages[pkg_dir]
        norm_dir = _normalize_relpath(pkg_dir, field=f"go.packages.{pkg_dir!r}")
        if not isinstance(pkg_table, dict):
            raise ConfigError(f"go.packages.{norm_dir!r} must be a table")
        if norm_dir in go_packages:
            raise ConfigError(f"go.packages: duplicate entry {norm_dir!r}")
        go_packages[norm_dir] = pkg_table

    raw_python = data.get("python", {})
    if not isinstance(raw_python, dict):
        raise ConfigError(f"[python] in {path} must be a table")

    unknown_python = sorted(set(raw_python) - _ALLOWED_PYTHON_KEYS)
    if unknown_python:
        raise ConfigError(
            f"unknown [python] keys in {path}: {', '.join(unknown_python)}"
        )

    raw_py_excludes = raw_python.get("exclude_dirs", [])
    if not isinstance(raw_py_excludes, list):
        raise ConfigError(
            "python.exclude_dirs must be a list of relative directory paths"
        )
    py_exclude_seen: set[str] = set()
    py_excludes: list[str] = []
    for index, entry in enumerate(raw_py_excludes):
        rel = _normalize_relpath(entry, field=f"python.exclude_dirs[{index}]")
        if rel in py_exclude_seen:
            raise ConfigError(f"python.exclude_dirs: duplicate entry {rel!r}")
        py_exclude_seen.add(rel)
        py_excludes.append(rel)

    raw_py_packages = raw_python.get("packages", {})
    if not isinstance(raw_py_packages, dict):
        raise ConfigError(f"[python.packages] in {path} must be a table")
    python_packages: dict[str, dict[str, Any]] = {}
    for pkg_dir in sorted(raw_py_packages):
        pkg_table = raw_py_packages[pkg_dir]
        norm_dir = _normalize_relpath(pkg_dir, field=f"python.packages.{pkg_dir!r}")
        if not isinstance(pkg_table, dict):
            raise ConfigError(f"python.packages.{norm_dir!r} must be a table")
        if norm_dir in python_packages:
            raise ConfigError(f"python.packages: duplicate entry {norm_dir!r}")
        python_packages[norm_dir] = pkg_table

    return SyncConfig(
        generated_module=generated_module,
        allow_manual_build_files=tuple(sorted(allowlist)),
        apko_locks=apko_locks,
        go_repo_naming_conventions=go_repo_naming_conventions,
        go_packages=go_packages,
        python_exclude_dirs=tuple(sorted(py_excludes)),
        python_packages=python_packages,
    )
