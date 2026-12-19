"""Parse [go.packages] overrides from bazel.toml and patch Gazelle Go BUILD files."""

from __future__ import annotations

import ast
import json
import re
from collections.abc import Sequence
from dataclasses import dataclass
from typing import Any

from bazel.sync import GAZELLE_GO_HEADER
from bazel.sync.config import ConfigError
from bazel.sync.python_gen import (
    _bazel_label_sort_key,
    _canonicalize_label,
    _render_glob_plus_list_kwarg,
    _render_string_dict_kwarg,
    _render_string_list_kwarg,
)

GO_OVERRIDES_SENTINEL = "# bazel-sync: go-overrides"

_ALLOWED_GO_PACKAGE_KEYS = frozenset(
    {
        "lib_testonly",
        "lib_visibility",
        "test_data",
        "test_data_glob",
        "test_data_glob_exclude",
        "test_env",
        "test_tags",
        "test_size",
        "test_timeout",
        "test_shard_count",
        "test_args",
        "test_visibility",
        "exports_files",
        "exports_files_visibility",
        "exports",
        "filegroups",
    }
)
_ALLOWED_EXPORT_KEYS = frozenset({"srcs", "visibility"})
_ALLOWED_FILEGROUP_KEYS = frozenset({"name", "srcs", "glob", "exclude", "visibility"})
_ALLOWED_TEST_SIZES = frozenset({"small", "medium", "large", "enormous"})
_ALLOWED_TEST_TIMEOUTS = frozenset({"short", "moderate", "long", "eternal"})
_TARGET_NAME_RE = re.compile(r"^[A-Za-z0-9_.-]+$")


class GoOverrideError(ConfigError):
    """Raised when a [go.packages] override or Go BUILD patch is invalid."""


@dataclass(frozen=True)
class GoExportSpec:
    """One exports_files(...) declaration appended to a generated Go BUILD file."""

    srcs: tuple[str, ...]
    visibility: tuple[str, ...] = ()


@dataclass(frozen=True)
class GoFilegroupSpec:
    """One filegroup(...) declaration appended to a generated Go BUILD file."""

    name: str
    srcs: tuple[str, ...] = ()
    glob: tuple[str, ...] = ()
    exclude: tuple[str, ...] = ()
    visibility: tuple[str, ...] = ()


@dataclass(frozen=True)
class GoPackageOverride:
    """Validated declarative overrides applied after Gazelle generates a Go BUILD file."""

    pkg_dir: str
    lib_testonly: bool = False
    lib_visibility: tuple[str, ...] = ()
    test_data: tuple[str, ...] = ()
    test_data_glob: tuple[str, ...] = ()
    test_data_glob_exclude: tuple[str, ...] = ()
    test_env: tuple[tuple[str, str], ...] = ()
    test_tags: tuple[str, ...] = ()
    test_size: str | None = None
    test_timeout: str | None = None
    test_shard_count: int | None = None
    test_args: tuple[str, ...] = ()
    test_visibility: tuple[str, ...] = ()
    exports: tuple[GoExportSpec, ...] = ()
    filegroups: tuple[GoFilegroupSpec, ...] = ()

    @property
    def build_relpath(self) -> str:
        return f"{self.pkg_dir}/BUILD"


def _validate_str_list(raw: object, *, field: str, source: str) -> tuple[str, ...]:
    if not isinstance(raw, list):
        raise GoOverrideError(f"{source}: {field} must be a list of strings")
    items: list[str] = []
    for index, entry in enumerate(raw):
        if not isinstance(entry, str) or not entry.strip():
            raise GoOverrideError(
                f"{source}: {field}[{index}] must be a non-empty string"
            )
        items.append(entry)
    return tuple(items)


def _merge_labels(labels: Sequence[str]) -> tuple[str, ...]:
    canonical = {_canonicalize_label(label) for label in labels}
    return tuple(sorted(canonical, key=_bazel_label_sort_key))


def parse_go_package_override(data: dict[str, Any], pkg_dir: str) -> GoPackageOverride:
    """Validate one [go.packages."<dir>"] table from bazel.toml."""
    source = f"bazel.toml [go.packages.{pkg_dir!r}]"
    unknown = sorted(set(data) - _ALLOWED_GO_PACKAGE_KEYS)
    if unknown:
        raise GoOverrideError(f"{source}: unknown keys: {', '.join(unknown)}")

    lib_testonly = False
    if "lib_testonly" in data:
        val = data["lib_testonly"]
        if not isinstance(val, bool):
            raise GoOverrideError(f"{source}: lib_testonly must be a boolean")
        lib_testonly = val

    lib_visibility = (
        _validate_str_list(
            data["lib_visibility"], field="lib_visibility", source=source
        )
        if "lib_visibility" in data
        else ()
    )

    test_data = (
        _validate_str_list(data["test_data"], field="test_data", source=source)
        if "test_data" in data
        else ()
    )
    test_data_glob = (
        _validate_str_list(
            data["test_data_glob"], field="test_data_glob", source=source
        )
        if "test_data_glob" in data
        else ()
    )
    test_data_glob_exclude = (
        _validate_str_list(
            data["test_data_glob_exclude"],
            field="test_data_glob_exclude",
            source=source,
        )
        if "test_data_glob_exclude" in data
        else ()
    )

    test_env_items: list[tuple[str, str]] = []
    if "test_env" in data:
        raw_env = data["test_env"]
        if not isinstance(raw_env, dict):
            raise GoOverrideError(f"{source}: test_env must be a table")
        for key in sorted(raw_env):
            val = raw_env[key]
            if not isinstance(key, str) or not key:
                raise GoOverrideError(
                    f"{source}: test_env keys must be non-empty strings"
                )
            if not isinstance(val, str):
                raise GoOverrideError(
                    f"{source}: test_env.{key} must be a string, got {val!r}"
                )
            test_env_items.append((key, val))

    test_tags = (
        _validate_str_list(data["test_tags"], field="test_tags", source=source)
        if "test_tags" in data
        else ()
    )
    test_args = (
        _validate_str_list(data["test_args"], field="test_args", source=source)
        if "test_args" in data
        else ()
    )
    test_visibility = (
        _validate_str_list(
            data["test_visibility"], field="test_visibility", source=source
        )
        if "test_visibility" in data
        else ()
    )

    test_size: str | None = None
    if "test_size" in data:
        raw_size = data["test_size"]
        if not isinstance(raw_size, str) or raw_size not in _ALLOWED_TEST_SIZES:
            raise GoOverrideError(
                f"{source}: test_size must be one of {sorted(_ALLOWED_TEST_SIZES)}, got {raw_size!r}"
            )
        test_size = raw_size

    test_timeout: str | None = None
    if "test_timeout" in data:
        raw_timeout = data["test_timeout"]
        if (
            not isinstance(raw_timeout, str)
            or raw_timeout not in _ALLOWED_TEST_TIMEOUTS
        ):
            raise GoOverrideError(
                f"{source}: test_timeout must be one of {sorted(_ALLOWED_TEST_TIMEOUTS)}, got {raw_timeout!r}"
            )
        test_timeout = raw_timeout

    test_shard_count: int | None = None
    if "test_shard_count" in data:
        raw_shard = data["test_shard_count"]
        if (
            isinstance(raw_shard, bool)
            or not isinstance(raw_shard, int)
            or raw_shard < 1
        ):
            raise GoOverrideError(
                f"{source}: test_shard_count must be a positive integer, got {raw_shard!r}"
            )
        test_shard_count = raw_shard

    exports: list[GoExportSpec] = []
    if "exports_files" in data:
        exp_srcs = _validate_str_list(
            data["exports_files"], field="exports_files", source=source
        )
        exp_vis = (
            _validate_str_list(
                data["exports_files_visibility"],
                field="exports_files_visibility",
                source=source,
            )
            if "exports_files_visibility" in data
            else ()
        )
        exports.append(GoExportSpec(srcs=exp_srcs, visibility=exp_vis))
    elif "exports_files_visibility" in data:
        raise GoOverrideError(
            f"{source}: exports_files_visibility requires exports_files"
        )

    if "exports" in data:
        raw_exports = data["exports"]
        if not isinstance(raw_exports, list):
            raise GoOverrideError(f"{source}: exports must be a list of tables")
        for idx, raw_exp in enumerate(raw_exports):
            prefix = f"exports[{idx}]"
            if not isinstance(raw_exp, dict):
                raise GoOverrideError(f"{source}: {prefix} must be a table")
            unknown_exp = sorted(set(raw_exp) - _ALLOWED_EXPORT_KEYS)
            if unknown_exp:
                raise GoOverrideError(
                    f"{source}: unknown keys in {prefix}: {', '.join(unknown_exp)}"
                )
            if "srcs" not in raw_exp:
                raise GoOverrideError(f"{source}: {prefix}.srcs is required")
            exp_srcs = _validate_str_list(
                raw_exp["srcs"], field=f"{prefix}.srcs", source=source
            )
            exp_vis = (
                _validate_str_list(
                    raw_exp["visibility"], field=f"{prefix}.visibility", source=source
                )
                if "visibility" in raw_exp
                else ()
            )
            exports.append(GoExportSpec(srcs=exp_srcs, visibility=exp_vis))

    filegroups: list[GoFilegroupSpec] = []
    if "filegroups" in data:
        raw_fgs = data["filegroups"]
        if not isinstance(raw_fgs, list):
            raise GoOverrideError(f"{source}: filegroups must be a list of tables")
        seen_names: set[str] = set()
        for idx, raw_fg in enumerate(raw_fgs):
            prefix = f"filegroups[{idx}]"
            if not isinstance(raw_fg, dict):
                raise GoOverrideError(f"{source}: {prefix} must be a table")
            unknown_fg = sorted(set(raw_fg) - _ALLOWED_FILEGROUP_KEYS)
            if unknown_fg:
                raise GoOverrideError(
                    f"{source}: unknown keys in {prefix}: {', '.join(unknown_fg)}"
                )
            if "name" not in raw_fg:
                raise GoOverrideError(f"{source}: {prefix}.name is required")
            fg_name = raw_fg["name"]
            if not isinstance(fg_name, str) or not _TARGET_NAME_RE.match(fg_name):
                raise GoOverrideError(
                    f"{source}: invalid filegroup name {fg_name!r} in {prefix}"
                )
            if fg_name in seen_names:
                raise GoOverrideError(f"{source}: duplicate filegroup name {fg_name!r}")
            seen_names.add(fg_name)
            fg_srcs = (
                _validate_str_list(
                    raw_fg["srcs"], field=f"{prefix}.srcs", source=source
                )
                if "srcs" in raw_fg
                else ()
            )
            fg_glob = (
                _validate_str_list(
                    raw_fg["glob"], field=f"{prefix}.glob", source=source
                )
                if "glob" in raw_fg
                else ()
            )
            fg_exclude = (
                _validate_str_list(
                    raw_fg["exclude"], field=f"{prefix}.exclude", source=source
                )
                if "exclude" in raw_fg
                else ()
            )
            fg_vis = (
                _validate_str_list(
                    raw_fg["visibility"], field=f"{prefix}.visibility", source=source
                )
                if "visibility" in raw_fg
                else ()
            )
            if not fg_srcs and not fg_glob:
                raise GoOverrideError(f"{source}: {prefix} must set srcs or glob")
            filegroups.append(
                GoFilegroupSpec(
                    name=fg_name,
                    srcs=fg_srcs,
                    glob=fg_glob,
                    exclude=fg_exclude,
                    visibility=fg_vis,
                )
            )

    return GoPackageOverride(
        pkg_dir=pkg_dir,
        lib_testonly=lib_testonly,
        lib_visibility=lib_visibility,
        test_data=test_data,
        test_data_glob=test_data_glob,
        test_data_glob_exclude=test_data_glob_exclude,
        test_env=tuple(test_env_items),
        test_tags=test_tags,
        test_size=test_size,
        test_timeout=test_timeout,
        test_shard_count=test_shard_count,
        test_args=test_args,
        test_visibility=test_visibility,
        exports=tuple(exports),
        filegroups=tuple(filegroups),
    )


def _strip_header_and_tail(build_text: str) -> str:
    lines = build_text.splitlines()
    if lines and lines[0] == GAZELLE_GO_HEADER:
        lines = lines[1:]
    for idx, line in enumerate(lines):
        if line == GO_OVERRIDES_SENTINEL:
            lines = lines[:idx]
            break
    while lines and not lines[-1].strip():
        lines.pop()
    return "\n".join(lines) + ("\n" if lines else "")


def _patch_rule_call(
    lines: list[str],
    call: ast.Call,
    kwarg_renders: dict[str, list[str]],
) -> tuple[int, int, list[str]]:
    """Return (start_line_0idx, end_line_0idx_excl, replacement_lines) for a rule call."""
    start_idx = call.lineno - 1
    end_idx = call.end_lineno or call.lineno
    call_lines = list(lines[start_idx:end_idx])

    # Replace existing matching kwargs from bottom to top so line offsets stay valid.
    existing_by_name: dict[str, ast.keyword] = {
        kw.arg: kw for kw in call.keywords if kw.arg is not None
    }
    present = sorted(
        (existing_by_name[name] for name in kwarg_renders if name in existing_by_name),
        key=lambda kw: kw.lineno,
        reverse=True,
    )
    for kw in present:
        assert kw.arg is not None
        rel_start = kw.lineno - 1 - start_idx
        rel_end = (kw.end_lineno or kw.lineno) - start_idx
        call_lines[rel_start:rel_end] = kwarg_renders[kw.arg]

    # Insert missing kwargs right before the closing ')' line.
    missing = [name for name in kwarg_renders if name not in existing_by_name]
    if missing:
        insert_pos = len(call_lines) - 1
        extra_lines: list[str] = []
        for name in missing:
            extra_lines.extend(kwarg_renders[name])
        call_lines[insert_pos:insert_pos] = extra_lines

    return start_idx, end_idx, call_lines


def _render_exports_and_filegroups(spec: GoPackageOverride) -> list[str]:
    if not spec.exports and not spec.filegroups:
        return []
    lines: list[str] = ["", GO_OVERRIDES_SENTINEL]
    for exp in spec.exports:
        exported = sorted(set(exp.srcs))
        exp_vis = _merge_labels(exp.visibility) if exp.visibility else ()
        lines.append("")
        if not exp_vis:
            if len(exported) == 1:
                lines.append(f"exports_files([{json.dumps(exported[0])}])")
            else:
                lines.append("exports_files([")
                lines.extend(f"    {json.dumps(item)}," for item in exported)
                lines.append("])")
        else:
            lines.append("exports_files(")
            if len(exported) == 1:
                lines.append(f"    [{json.dumps(exported[0])}],")
            else:
                lines.append("    [")
                lines.extend(f"        {json.dumps(item)}," for item in exported)
                lines.append("    ],")
            lines.extend(_render_string_list_kwarg("visibility", exp_vis))
            lines.append(")")
    for fg in sorted(spec.filegroups, key=lambda item: item.name):
        fg_srcs = _merge_labels(fg.srcs) if fg.srcs else ()
        fg_vis = _merge_labels(fg.visibility) if fg.visibility else ()
        lines.extend(
            [
                "",
                "filegroup(",
                f"    name = {json.dumps(fg.name)},",
                *_render_glob_plus_list_kwarg("srcs", fg.glob, fg.exclude, fg_srcs),
            ]
        )
        if fg_vis:
            lines.extend(_render_string_list_kwarg("visibility", fg_vis))
        lines.append(")")
    return lines


def apply_go_overrides(build_text: str, spec: GoPackageOverride) -> str:
    """Apply declarative [go.packages] overrides idempotently onto a Gazelle Go BUILD file."""
    body = _strip_header_and_tail(build_text)
    try:
        tree = ast.parse(body, filename=spec.build_relpath)
    except SyntaxError as exc:
        raise GoOverrideError(
            f"{spec.build_relpath}: failed to parse generated Go BUILD: {exc}"
        ) from exc

    lib_kwargs: dict[str, list[str]] = {}
    if spec.lib_testonly:
        lib_kwargs["testonly"] = ["    testonly = True,"]
    if spec.lib_visibility:
        lib_kwargs["visibility"] = _render_string_list_kwarg(
            "visibility", _merge_labels(spec.lib_visibility)
        )

    test_kwargs: dict[str, list[str]] = {}
    if spec.test_size is not None:
        test_kwargs["size"] = [f"    size = {json.dumps(spec.test_size)},"]
    if spec.test_timeout is not None:
        test_kwargs["timeout"] = [f"    timeout = {json.dumps(spec.test_timeout)},"]
    if spec.test_shard_count is not None:
        test_kwargs["shard_count"] = [f"    shard_count = {spec.test_shard_count},"]
    if spec.test_args:
        test_kwargs["args"] = _render_string_list_kwarg("args", spec.test_args)
    if spec.test_data_glob or spec.test_data:
        merged_data = _merge_labels(spec.test_data) if spec.test_data else ()
        test_kwargs["data"] = _render_glob_plus_list_kwarg(
            "data", spec.test_data_glob, spec.test_data_glob_exclude, merged_data
        )
    if spec.test_env:
        test_kwargs["env"] = _render_string_dict_kwarg("env", spec.test_env)
    if spec.test_tags:
        test_kwargs["tags"] = _render_string_list_kwarg(
            "tags", sorted(set(spec.test_tags))
        )
    if spec.test_visibility:
        test_kwargs["visibility"] = _render_string_list_kwarg(
            "visibility", _merge_labels(spec.test_visibility)
        )

    lines = body.splitlines()
    edits: list[tuple[int, int, list[str]]] = []
    saw_lib = False
    saw_test = False
    for node in tree.body:
        if not (
            isinstance(node, ast.Expr)
            and isinstance(node.value, ast.Call)
            and isinstance(node.value.func, ast.Name)
        ):
            continue
        fn = node.value.func.id
        if fn == "go_library" and lib_kwargs:
            saw_lib = True
            edits.append(_patch_rule_call(lines, node.value, lib_kwargs))
        elif fn == "go_test" and test_kwargs:
            saw_test = True
            edits.append(_patch_rule_call(lines, node.value, test_kwargs))

    if lib_kwargs and not saw_lib:
        raise GoOverrideError(
            f"{spec.build_relpath}: go_library overrides configured, but Gazelle generated no go_library"
        )
    if test_kwargs and not saw_test:
        raise GoOverrideError(
            f"{spec.build_relpath}: test overrides configured, but Gazelle generated no go_test"
        )

    for start_idx, end_idx, replacement in sorted(
        edits, key=lambda e: e[0], reverse=True
    ):
        lines[start_idx:end_idx] = replacement

    tail = _render_exports_and_filegroups(spec)
    result_lines = [GAZELLE_GO_HEADER, *lines, *tail]
    return "\n".join(result_lines) + "\n"
