"""Closed-world sync engine and CLI for bazel-sync."""

from __future__ import annotations

import argparse
import functools
import hashlib
import json
import os
import re
import sys
from collections.abc import Sequence
from dataclasses import dataclass
from pathlib import Path

from bazel.sync import (
    GAZELLE_GO_HEADER,
    GAZELLE_GO_HEADER_BYTES,
    GENERATED_HEADER_BYTES,
)
from bazel.sync.config import (
    BUILD_FILENAMES,
    DEFAULT_CONFIG_FILE,
    ConfigError,
    SyncConfig,
    load_config,
)
from bazel.sync.go_overrides import (
    GoOverrideError,
    apply_go_overrides,
    parse_go_package_override,
)
from bazel.sync.go_repo_config import (
    GO_REPO_CONFIG_PATH,
    render_go_repo_config,
)
from bazel.sync.image_toml import (
    IMAGE_MANIFEST_FILENAME,
    ImageTomlError,
    load_image_manifest,
    render_image_build,
)
from bazel.sync.images_gen import (
    DIGESTS_BUILD_PATH,
    IMAGES_BUILD_PATH,
    render_digests_build,
    render_images_build,
)
from bazel.sync.module_gen import render_generated_module
from bazel.sync.python_gen import (
    PY_MANIFEST_FILENAME,
    PyTomlError,
    load_py_package,
    load_py_package_from_manifest,
    load_uv_lock_packages,
    parse_py_manifest_data,
    render_py_build,
)
from bazel.sync.starlark import (
    StarlarkParseError,
    discover_push_targets,
    is_pure_go_build,
)

SKIP_DIR_NAMES = frozenset(
    {
        ".git",
        "node_modules",
        ".claude",
        ".ruff_cache",
        "bb-out",
        "__pycache__",
    }
)

_MAX_HEADER_READ_LEN = (
    max(len(GENERATED_HEADER_BYTES), len(GAZELLE_GO_HEADER_BYTES)) + 1
)
_GO_SOURCE_SUFFIXES = (".go", ".proto")
_HEADER_SUFFIXES = (".bazel", ".bzl", ".WORKSPACE")
# The scan skips each other file before it asks the disk about it.
_SCANNED_NAMES = BUILD_FILENAMES | {IMAGE_MANIFEST_FILENAME, PY_MANIFEST_FILENAME}
_SCANNED_SUFFIXES = (".py", *_GO_SOURCE_SUFFIXES, *_HEADER_SUFFIXES)
GO_SYNC_STAMP_PATH = "bazel/.sync-go.stamp"
_GO_SYNC_STAMP_VERSION = "v2"


@dataclass(frozen=True)
class WorkspaceScan:
    """Workspace-relative BUILD files, image.toml/py.toml manifests, and generated files."""

    build_files: frozenset[str]
    generated_files: frozenset[str]
    image_manifests: frozenset[str] = frozenset()
    py_manifests: frozenset[str] = frozenset()
    py_source_dirs: frozenset[str] = frozenset()
    gazelle_go_files: frozenset[str] = frozenset()
    go_source_files: frozenset[str] = frozenset()
    go_source_dirs: frozenset[str] = frozenset()


@dataclass(frozen=True)
class SyncResult:
    """Outcome of checking or syncing a workspace."""

    created: tuple[str, ...]
    updated: tuple[str, ...]
    deleted: tuple[str, ...]
    unchanged: tuple[str, ...]
    unlisted_build_files: tuple[str, ...]
    missing_allowlist_entries: tuple[str, ...]
    overlapping_allowlist_entries: tuple[str, ...]
    check_only: bool
    gazelle_mode: str = "full"
    gazelle_dirs: tuple[str, ...] = ()

    @property
    def closed_world_ok(self) -> bool:
        return not (
            self.unlisted_build_files
            or self.missing_allowlist_entries
            or self.overlapping_allowlist_entries
        )

    @property
    def up_to_date(self) -> bool:
        return not (self.created or self.updated or self.deleted)

    @property
    def ok(self) -> bool:
        if not self.closed_world_ok:
            return False
        if self.check_only:
            return self.up_to_date
        return True


def _should_skip_dir(name: str) -> bool:
    return name in SKIP_DIR_NAMES or name.startswith("bazel-") or name.endswith(".venv")


def _matches_first_line(head: bytes, header_bytes: bytes) -> bool:
    if not head.startswith(header_bytes):
        return False
    rest = head[len(header_bytes) : len(header_bytes) + 1]
    return rest in (b"", b"\n", b"\r")


def _read_header_prefix(path: str | Path, size: int) -> bytes | None:
    try:
        with open(path, "rb") as handle:
            return handle.read(size)
    except OSError:
        return None


def has_generated_header(path: Path) -> bool:
    """Return True when the first line of path equals GENERATED_HEADER."""
    head = _read_header_prefix(path, len(GENERATED_HEADER_BYTES) + 1)
    return head is not None and _matches_first_line(head, GENERATED_HEADER_BYTES)


def has_gazelle_go_header(path: Path) -> bool:
    """Return True when the first line of path equals GAZELLE_GO_HEADER."""
    head = _read_header_prefix(path, len(GAZELLE_GO_HEADER_BYTES) + 1)
    return head is not None and _matches_first_line(head, GAZELLE_GO_HEADER_BYTES)


def _dir_has_go_sources(directory: Path) -> bool:
    """Return True if any *.go file exists directly in directory."""
    try:
        with os.scandir(directory) as entries:
            for entry in entries:
                if entry.name.endswith(".go") and entry.is_file():
                    return True
    except OSError:
        return False
    return False


def _is_excluded_py_dir(rel_dir: str, exclude_dirs: Sequence[str]) -> bool:
    for ex in exclude_dirs:
        if rel_dir == ex or rel_dir.startswith(f"{ex}/"):
            return True
    return False


@functools.lru_cache(maxsize=None)
def _doublestar_to_regex(pattern: str) -> re.Pattern[str]:
    """Compile a Gazelle doublestar glob pattern to an anchored regex."""
    parts: list[str] = ["\\A"]
    idx = 0
    length = len(pattern)
    while idx < length:
        if pattern.startswith("**/", idx):
            parts.append("(?:.*/)?")
            idx += 3
        elif pattern.startswith("/**", idx):
            parts.append("(?:/.*)?")
            idx += 3
        elif pattern.startswith("**", idx):
            parts.append(".*")
            idx += 2
        elif pattern[idx] == "*":
            parts.append("[^/]*")
            idx += 1
        elif pattern[idx] == "?":
            parts.append("[^/]")
            idx += 1
        else:
            parts.append(re.escape(pattern[idx]))
            idx += 1
    parts.append("\\Z")
    return re.compile("".join(parts))


def _collect_gazelle_exclusions(
    root: Path,
    scan: WorkspaceScan,
    extra_builds: dict[str, str] | None = None,
) -> tuple[list[tuple[str, str]], set[str], list[str]]:
    """Collect # gazelle:exclude, # gazelle:ignore, and .bazelignore rules."""
    bazelignore_prefixes: list[str] = []
    bazelignore = root / ".bazelignore"
    if bazelignore.is_file():
        try:
            for raw_line in bazelignore.read_text(encoding="utf-8").splitlines():
                entry = raw_line.strip().strip("/")
                if entry and not entry.startswith("#"):
                    bazelignore_prefixes.append(entry)
        except OSError:
            pass

    build_sources: dict[str, str] = {}
    for rel_path in sorted(scan.build_files - scan.gazelle_go_files):
        if extra_builds and rel_path in extra_builds:
            continue
        try:
            build_sources[rel_path] = (root / rel_path).read_text(encoding="utf-8")
        except OSError:
            continue
    if extra_builds:
        for rel_path, content in sorted(extra_builds.items()):
            if Path(rel_path).name in BUILD_FILENAMES:
                build_sources[rel_path] = content

    excludes: list[tuple[str, str]] = []
    ignored_dirs: set[str] = set()
    for rel_path, content in sorted(build_sources.items()):
        rel_dir = Path(rel_path).parent.as_posix()
        if rel_dir == ".":
            rel_dir = ""
        for line in content.splitlines():
            stripped = line.strip()
            if stripped == "# gazelle:ignore":
                ignored_dirs.add(rel_dir)
            elif stripped.startswith("# gazelle:exclude "):
                pat = stripped[len("# gazelle:exclude ") :].strip()
                if pat:
                    excludes.append((rel_dir, pat))

    return excludes, ignored_dirs, bazelignore_prefixes


def _is_gazelle_excluded_dir(
    rel_dir: str,
    excludes: Sequence[tuple[str, str]],
    ignored_dirs: set[str],
    bazelignore_prefixes: Sequence[str],
) -> bool:
    """Return True when Gazelle skips rel_dir during a normal repo walk."""
    if rel_dir in ignored_dirs:
        return True
    for prefix in bazelignore_prefixes:
        if rel_dir == prefix or rel_dir.startswith(f"{prefix}/"):
            return True
    for base, pat in excludes:
        norm_pat = pat.strip("/")
        if norm_pat == ".":
            if not base or rel_dir == base or rel_dir.startswith(f"{base}/"):
                return True
            continue
        if base:
            if rel_dir == base or not rel_dir.startswith(f"{base}/"):
                continue
            sub = rel_dir[len(base) + 1 :]
        else:
            if not rel_dir:
                continue
            sub = rel_dir
        regex = _doublestar_to_regex(norm_pat)
        segments = sub.split("/")
        for idx in range(1, len(segments) + 1):
            if regex.match("/".join(segments[:idx])):
                return True
    return False


def _extract_go_package_name(path: Path) -> str | None:
    """Return the Go package identifier declared in a .go file, or None."""
    try:
        handle = open(path, encoding="utf-8", errors="replace")
    except OSError:
        return None
    in_block_comment = False
    with handle:
        for raw_line in handle:
            line = raw_line
            while True:
                line = line.lstrip()
                if not line:
                    break
                if in_block_comment:
                    end = line.find("*/")
                    if end == -1:
                        line = ""
                        break
                    in_block_comment = False
                    line = line[end + 2 :]
                    continue
                if line.startswith("//"):
                    line = ""
                    break
                if line.startswith("/*"):
                    in_block_comment = True
                    line = line[2:]
                    continue
                break
            if not line:
                continue
            if line.startswith(("package ", "package\t")):
                rest = line[len("package") :].lstrip()
                for sep in ("//", "/*", ";"):
                    pos = rest.find(sep)
                    if pos != -1:
                        rest = rest[:pos]
                tokens = rest.split()
                return tokens[0] if tokens else None
            return None
    return None


def _group_go_source_files_by_dir(
    go_source_files: frozenset[str],
) -> dict[str, list[str]]:
    grouped: dict[str, list[str]] = {}
    for rel_path in sorted(go_source_files):
        rel_dir = Path(rel_path).parent.as_posix()
        if rel_dir == ".":
            rel_dir = ""
        grouped.setdefault(rel_dir, []).append(rel_path)
    return grouped


def _collect_go_dir_packages(
    root: Path,
    scan: WorkspaceScan,
) -> dict[str, list[str]]:
    """Map each Go/proto directory to its sorted unique Go package names."""
    grouped = _group_go_source_files_by_dir(scan.go_source_files)
    result: dict[str, list[str]] = {}
    for rel_dir in sorted(scan.go_source_dirs):
        pkgs: set[str] = set()
        for rel_path in grouped.get(rel_dir, ()):
            if rel_path.endswith(".go") and not rel_path.endswith("_test.go"):
                pkg_name = _extract_go_package_name(root / rel_path)
                if pkg_name is not None:
                    pkgs.add(pkg_name)
        result[rel_dir] = sorted(pkgs)
    return result


def _compute_go_global_stamp(
    root: Path,
    config: SyncConfig,
    scan: WorkspaceScan,
) -> str:
    """Hash repo-wide Gazelle Go/proto inputs that can affect any overridden package."""
    h = hashlib.sha256()
    h.update(f"global:{_GO_SYNC_STAMP_VERSION}\0".encode("utf-8"))

    go_mod_path = root / "go.mod"
    if go_mod_path.is_file():
        h.update(b"go_mod\0" + go_mod_path.read_bytes() + b"\0")
    repo_cfg = render_go_repo_config(
        root, naming_conventions=config.go_repo_naming_conventions
    )
    h.update(b"go_repo_config\0" + (repo_cfg or "").encode("utf-8") + b"\0")

    go_overrides_src = root / "bazel/sync/go_overrides.py"
    if go_overrides_src.is_file():
        h.update(b"go_overrides_py\0" + go_overrides_src.read_bytes() + b"\0")

    bazelignore = root / ".bazelignore"
    if bazelignore.is_file():
        try:
            h.update(b"bazelignore\0" + bazelignore.read_bytes() + b"\0")
        except OSError:
            pass

    h.update(b"directives\0")
    manual_builds = scan.build_files - scan.gazelle_go_files - scan.generated_files
    for rel_path in sorted(manual_builds):
        full_path = root / rel_path
        rel_dir = Path(rel_path).parent.as_posix()
        if rel_dir == ".":
            rel_dir = ""
        try:
            raw = full_path.read_bytes()
        except OSError:
            continue
        if rel_dir in scan.go_source_dirs:
            h.update(b"B:" + rel_path.encode("utf-8") + b"\0" + raw + b"\0")
        else:
            directives = [
                line.strip()
                for line in raw.splitlines()
                if line.lstrip().startswith(b"# gazelle:")
            ]
            if directives:
                h.update(
                    b"D:"
                    + rel_path.encode("utf-8")
                    + b"\0"
                    + b"\n".join(directives)
                    + b"\0"
                )
    return h.hexdigest()


def _compute_go_override_package_hash(
    root: Path,
    pkg_dir: str,
    override_table: dict[str, object],
    dir_source_files: Sequence[str],
) -> str | None:
    """Hash one overridden Go package's config, local *.go/*.proto files, and BUILD."""
    build_path = root / pkg_dir / "BUILD" if pkg_dir else root / "BUILD"
    try:
        build_bytes = build_path.read_bytes()
    except OSError:
        return None
    h = hashlib.sha256()
    h.update(f"pkg:{_GO_SYNC_STAMP_VERSION}\0".encode("utf-8"))
    override_json = json.dumps(override_table, sort_keys=True, separators=(",", ":"))
    h.update(b"override\0" + override_json.encode("utf-8") + b"\0")
    h.update(b"sources\0")
    for rel_path in sorted(dir_source_files):
        try:
            raw = (root / rel_path).read_bytes()
        except OSError:
            return None
        h.update(rel_path.encode("utf-8") + b"\0" + raw + b"\0")
    h.update(b"build\0" + build_bytes + b"\0")
    return h.hexdigest()


def _load_go_sync_state(root: Path) -> dict[str, object] | None:
    """Load the v2 JSON Go sync stamp if present and structurally valid."""
    stamp_file = root / GO_SYNC_STAMP_PATH
    if not stamp_file.is_file():
        return None
    try:
        data = json.loads(stamp_file.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    if not isinstance(data, dict):
        return None
    if data.get("version") != _GO_SYNC_STAMP_VERSION:
        return None
    if not isinstance(data.get("stamp"), str) or not data["stamp"]:
        return None
    if not isinstance(data.get("global"), str):
        return None
    if not isinstance(data.get("go_dir_packages"), dict):
        return None
    if not isinstance(data.get("packages"), dict):
        return None
    return data


def _find_clean_and_removed_overridden_go(
    root: Path,
    config: SyncConfig,
    scan: WorkspaceScan,
    expected_paths: frozenset[str],
    allowlist: frozenset[str],
) -> tuple[frozenset[str], frozenset[str]]:
    """Return (clean_overridden_dirs, removed_override_builds) relative to last stamp."""
    prev = _load_go_sync_state(root)
    if prev is None:
        return frozenset(), frozenset()

    if prev["global"] != _compute_go_global_stamp(root, config, scan):
        return frozenset(), frozenset()

    prev_go_dirs = prev["go_dir_packages"]
    assert isinstance(prev_go_dirs, dict)
    curr_go_dirs = _collect_go_dir_packages(root, scan)
    for rel_dir, prev_pkgs in prev_go_dirs.items():
        if rel_dir not in curr_go_dirs or curr_go_dirs[rel_dir] != prev_pkgs:
            return frozenset(), frozenset()

    prev_packages = prev["packages"]
    assert isinstance(prev_packages, dict)
    dir_sources = _group_go_source_files_by_dir(scan.go_source_files)

    clean_dirs: set[str] = set()
    for pkg_dir, table in sorted(config.go_packages.items()):
        build_rel = f"{pkg_dir}/BUILD"
        if (
            build_rel not in scan.gazelle_go_files
            or build_rel not in scan.build_files
            or build_rel in expected_paths
            or build_rel in allowlist
            or not _dir_has_go_sources(root / pkg_dir)
        ):
            continue
        prev_hash = prev_packages.get(pkg_dir)
        if not isinstance(prev_hash, str):
            continue
        curr_hash = _compute_go_override_package_hash(
            root, pkg_dir, table, dir_sources.get(pkg_dir, ())
        )
        if curr_hash is not None and curr_hash == prev_hash:
            clean_dirs.add(pkg_dir)

    removed_override_builds: set[str] = set()
    for prev_pkg_dir in prev_packages:
        if isinstance(prev_pkg_dir, str) and prev_pkg_dir not in config.go_packages:
            build_rel = f"{prev_pkg_dir}/BUILD"
            if build_rel in scan.gazelle_go_files:
                removed_override_builds.add(build_rel)

    return frozenset(clean_dirs), frozenset(removed_override_builds)


def scan_workspace(workspace: Path) -> WorkspaceScan:
    """Walk the workspace once to find BUILD files, manifests, and generated files."""
    build_files: set[str] = set()
    generated_files: set[str] = set()
    gazelle_go_files: set[str] = set()
    image_manifests: set[str] = set()
    py_manifests: set[str] = set()
    py_source_dirs: set[str] = set()
    go_source_files: set[str] = set()
    go_source_dirs: set[str] = set()
    root_path = workspace.resolve()

    for current_dir, dirnames, filenames in os.walk(root_path):
        dirnames[:] = [name for name in sorted(dirnames) if not _should_skip_dir(name)]
        # Plain strings: Path objects would take most of the time of this walk.
        rel_dir = os.path.relpath(current_dir, root_path)
        if rel_dir == ".":
            rel_dir = ""
        has_py_src = False
        has_go_src = False
        for filename in filenames:
            if filename not in _SCANNED_NAMES and not filename.endswith(
                _SCANNED_SUFFIXES
            ):
                continue
            full_path = f"{current_dir}/{filename}"
            if os.path.islink(full_path):
                continue
            rel_path = f"{rel_dir}/{filename}" if rel_dir else filename
            if filename in BUILD_FILENAMES:
                build_files.add(rel_path)
            if filename == IMAGE_MANIFEST_FILENAME:
                image_manifests.add(rel_path)
            if filename == PY_MANIFEST_FILENAME:
                py_manifests.add(rel_path)
            if filename.endswith(".py"):
                has_py_src = True
            if filename.endswith(_GO_SOURCE_SUFFIXES):
                go_source_files.add(rel_path)
                has_go_src = True
            if filename in BUILD_FILENAMES or filename.endswith(_HEADER_SUFFIXES):
                head = _read_header_prefix(full_path, _MAX_HEADER_READ_LEN)
                if head is not None:
                    if _matches_first_line(head, GENERATED_HEADER_BYTES):
                        generated_files.add(rel_path)
                    elif _matches_first_line(head, GAZELLE_GO_HEADER_BYTES):
                        gazelle_go_files.add(rel_path)
        if has_py_src and rel_dir:
            py_source_dirs.add(rel_dir)
        if has_go_src:
            go_source_dirs.add(rel_dir)

    return WorkspaceScan(
        build_files=frozenset(build_files),
        generated_files=frozenset(generated_files),
        image_manifests=frozenset(image_manifests),
        py_manifests=frozenset(py_manifests),
        py_source_dirs=frozenset(py_source_dirs),
        gazelle_go_files=frozenset(gazelle_go_files),
        go_source_files=frozenset(go_source_files),
        go_source_dirs=frozenset(go_source_dirs),
    )


def compute_expected_files(
    workspace: Path,
    config: SyncConfig,
    scan: WorkspaceScan,
) -> dict[str, str]:
    """Compute the full map of expected generated files and their contents."""
    reserved_paths = {
        config.generated_module,
        GO_REPO_CONFIG_PATH,
        IMAGES_BUILD_PATH,
        DIGESTS_BUILD_PATH,
    }
    generated_image_builds: dict[str, str] = {}
    merged_apko_locks: dict[str, str] = dict(config.apko_locks)

    for manifest_rel in sorted(scan.image_manifests):
        manifest = load_image_manifest(workspace, manifest_rel)
        if manifest.build_relpath in reserved_paths:
            raise ImageTomlError(
                f"{manifest_rel}: generated output {manifest.build_relpath!r} "
                "collides with a reserved bazel-sync output"
            )
        generated_image_builds[manifest.build_relpath] = render_image_build(manifest)
        if manifest.is_tier2:
            assert manifest.lock_repo is not None
            assert manifest.apko_lock_label is not None
            existing = merged_apko_locks.get(manifest.lock_repo)
            if existing is not None and existing != manifest.apko_lock_label:
                raise ImageTomlError(
                    f"{manifest_rel}: apko lock repo {manifest.lock_repo!r} "
                    f"conflicts with existing mapping {existing!r}"
                )
            merged_apko_locks[manifest.lock_repo] = manifest.apko_lock_label

    allowlist_dirs = {
        Path(path).parent.as_posix()
        for path in config.allow_manual_build_files
        if Path(path).parent.as_posix() != "."
    }
    py_manifest_dirs = {
        (
            Path(manifest_rel).parent.as_posix()
            if Path(manifest_rel).parent.as_posix() != "."
            else ""
        ): manifest_rel
        for manifest_rel in sorted(scan.py_manifests)
    }
    auto_py_dirs = sorted(
        rel_dir
        for rel_dir in scan.py_source_dirs
        if rel_dir not in py_manifest_dirs
        and rel_dir not in config.python_packages
        and rel_dir not in allowlist_dirs
        and f"{rel_dir}/BUILD" not in generated_image_builds
        and not _is_excluded_py_dir(rel_dir, config.python_exclude_dirs)
    )

    generated_py_builds: dict[str, str] = {}
    if py_manifest_dirs or config.python_packages or auto_py_dirs:
        uv_packages = load_uv_lock_packages(workspace)
        for rel_dir, manifest_rel in sorted(py_manifest_dirs.items()):
            if rel_dir in config.python_packages:
                raise PyTomlError(
                    f"{manifest_rel}: conflicts with [python.packages.{rel_dir!r}] in bazel.toml"
                )
            pkg = load_py_package(workspace, manifest_rel, uv_packages=uv_packages)
            build_relpath = pkg.manifest.build_relpath
            if (
                build_relpath in reserved_paths
                or build_relpath in generated_image_builds
            ):
                raise PyTomlError(
                    f"{manifest_rel}: generated output {build_relpath!r} "
                    "collides with another bazel-sync output"
                )
            generated_py_builds[build_relpath] = render_py_build(pkg)

        for rel_dir in sorted(config.python_packages):
            rel_manifest = f"{rel_dir}/{PY_MANIFEST_FILENAME}"
            manifest = parse_py_manifest_data(
                config.python_packages[rel_dir], rel_manifest
            )
            build_relpath = manifest.build_relpath
            if (
                build_relpath in reserved_paths
                or build_relpath in generated_image_builds
            ):
                raise PyTomlError(
                    f"bazel.toml [python.packages.{rel_dir!r}]: generated output "
                    f"{build_relpath!r} collides with another bazel-sync output"
                )
            pkg = load_py_package_from_manifest(
                workspace, manifest, uv_packages=uv_packages
            )
            generated_py_builds[build_relpath] = render_py_build(pkg)

        for rel_dir in auto_py_dirs:
            rel_manifest = f"{rel_dir}/{PY_MANIFEST_FILENAME}"
            manifest = parse_py_manifest_data({}, rel_manifest)
            pkg = load_py_package_from_manifest(
                workspace, manifest, uv_packages=uv_packages
            )
            generated_py_builds[manifest.build_relpath] = render_py_build(pkg)

    source_build_files = [
        path
        for path in scan.build_files
        if path not in {IMAGES_BUILD_PATH, DIGESTS_BUILD_PATH}
        and path not in scan.generated_files
        and path not in scan.gazelle_go_files
        and path not in generated_image_builds
        and path not in generated_py_builds
    ]
    targets = discover_push_targets(
        workspace,
        source_build_files,
        extra_sources=generated_image_builds,
    )

    expected: dict[str, str] = {
        config.generated_module: render_generated_module(merged_apko_locks),
        IMAGES_BUILD_PATH: render_images_build(targets),
        DIGESTS_BUILD_PATH: render_digests_build(targets),
    }
    go_repo_config = render_go_repo_config(
        workspace,
        naming_conventions=config.go_repo_naming_conventions,
    )
    if go_repo_config is not None:
        expected[GO_REPO_CONFIG_PATH] = go_repo_config
    expected.update(generated_image_builds)
    expected.update(generated_py_builds)
    return expected


def sync_workspace(
    workspace: Path,
    *,
    check: bool = False,
    seed_go: bool = False,
    post_gazelle: bool = False,
    config_path: Path | None = None,
) -> SyncResult:
    """Run closed-world validation and (unless check=True) sync generated files."""
    if check and (seed_go or post_gazelle):
        raise ValueError("check=True cannot be combined with seed_go or post_gazelle")

    root = workspace.resolve()
    config = load_config(root, config_path=config_path)
    scan = scan_workspace(root)
    expected = compute_expected_files(root, config, scan)

    expected_paths = frozenset(expected)
    allowlist = frozenset(config.allow_manual_build_files)

    go_override_by_build = {
        spec.build_relpath: spec
        for spec in (
            parse_go_package_override(table, pkg_dir)
            for pkg_dir, table in sorted(config.go_packages.items())
        )
    }
    for rel_path in sorted(go_override_by_build):
        if rel_path in expected_paths:
            raise GoOverrideError(
                f"bazel.toml [go.packages]: {rel_path!r} collides with another bazel-sync output"
            )

    to_stamp: dict[str, bytes] = {}
    missing_go_override_builds: list[str] = []
    if post_gazelle:
        for rel_path in sorted(scan.build_files):
            if (
                rel_path in expected_paths
                or rel_path in allowlist
                or rel_path in scan.generated_files
            ):
                continue
            full_path = root / rel_path
            if rel_path in go_override_by_build:
                if not _dir_has_go_sources(full_path.parent):
                    continue
                raw_bytes = full_path.read_bytes()
                patched_bytes = apply_go_overrides(
                    raw_bytes.decode("utf-8"), go_override_by_build[rel_path]
                ).encode("utf-8")
                if rel_path not in scan.gazelle_go_files or raw_bytes != patched_bytes:
                    to_stamp[rel_path] = patched_bytes
                continue
            if rel_path in scan.gazelle_go_files:
                continue
            if not _dir_has_go_sources(full_path.parent):
                continue
            content = full_path.read_text(encoding="utf-8")
            if is_pure_go_build(content):
                to_stamp[rel_path] = f"{GAZELLE_GO_HEADER}\n{content}".encode("utf-8")
    elif not seed_go:
        for rel_path, spec in sorted(go_override_by_build.items()):
            if rel_path in allowlist:
                continue
            full_path = root / rel_path
            if not full_path.is_file():
                if check:
                    missing_go_override_builds.append(rel_path)
                continue
            if rel_path in scan.gazelle_go_files:
                raw_bytes = full_path.read_bytes()
                patched_bytes = apply_go_overrides(
                    raw_bytes.decode("utf-8"), spec
                ).encode("utf-8")
                if raw_bytes != patched_bytes:
                    to_stamp[rel_path] = patched_bytes

    clean_overridden_dirs: frozenset[str] = frozenset()
    removed_override_builds: frozenset[str] = frozenset()
    if seed_go:
        clean_overridden_dirs, removed_override_builds = (
            _find_clean_and_removed_overridden_go(
                root, config, scan, expected_paths, allowlist
            )
        )
    clean_overridden_builds = frozenset(f"{d}/BUILD" for d in clean_overridden_dirs)

    gazelle_go_files = scan.gazelle_go_files | frozenset(to_stamp)
    valid_gazelle_go_files = frozenset(
        path
        for path in gazelle_go_files
        if path in scan.build_files
        and path not in expected_paths
        and path not in allowlist
        and _dir_has_go_sources((root / path).parent)
        and not (
            seed_go
            and (
                (path in go_override_by_build and path not in clean_overridden_builds)
                or path in removed_override_builds
            )
        )
    )
    stale_gazelle_go_files = frozenset(
        path
        for path in gazelle_go_files
        if path not in valid_gazelle_go_files
        and path not in expected_paths
        and path not in allowlist
    )

    unlisted_build_files = tuple(
        sorted(
            path
            for path in scan.build_files
            if path not in expected_paths
            and path not in allowlist
            and path not in scan.generated_files
            and path not in gazelle_go_files
        )
    )
    missing_allowlist_entries = tuple(
        sorted(path for path in allowlist if not (root / path).is_file())
    )
    overlapping_allowlist_entries = tuple(
        sorted(
            allowlist
            & (expected_paths | gazelle_go_files | frozenset(go_override_by_build))
        )
    )

    created: list[str] = list(missing_go_override_builds)
    updated: list[str] = []
    unchanged: list[str] = []
    deleted = sorted((scan.generated_files - expected_paths) | stale_gazelle_go_files)

    for rel_path in sorted(expected):
        target = root / rel_path
        desired_bytes = expected[rel_path].encode("utf-8")
        if not target.is_file():
            created.append(rel_path)
        elif target.read_bytes() != desired_bytes:
            updated.append(rel_path)
        else:
            unchanged.append(rel_path)

    created.sort()
    updated = sorted([*updated, *to_stamp])

    gazelle_mode = "full"
    gazelle_dirs: tuple[str, ...] = ()
    if seed_go and clean_overridden_dirs:
        excludes, ignored_dirs, bazelignore_prefixes = _collect_gazelle_exclusions(
            root, scan, extra_builds=expected
        )
        target_dirs = sorted(
            (rel_dir or ".")
            for rel_dir in scan.go_source_dirs
            if rel_dir not in clean_overridden_dirs
            and not _is_gazelle_excluded_dir(
                rel_dir, excludes, ignored_dirs, bazelignore_prefixes
            )
        )
        if target_dirs:
            gazelle_mode = "dirs"
            gazelle_dirs = tuple(target_dirs)
        else:
            gazelle_mode = "skip"

    result = SyncResult(
        created=tuple(created),
        updated=tuple(updated),
        deleted=tuple(deleted),
        unchanged=tuple(unchanged),
        unlisted_build_files=unlisted_build_files,
        missing_allowlist_entries=missing_allowlist_entries,
        overlapping_allowlist_entries=overlapping_allowlist_entries,
        check_only=check,
        gazelle_mode=gazelle_mode,
        gazelle_dirs=gazelle_dirs,
    )

    if check or not result.closed_world_ok:
        return result

    for rel_path in created + [path for path in updated if path in expected]:
        target = root / rel_path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(expected[rel_path].encode("utf-8"))

    for rel_path, stamped_bytes in to_stamp.items():
        (root / rel_path).write_bytes(stamped_bytes)

    for rel_path in deleted:
        target = root / rel_path
        if target.exists() or target.is_symlink():
            target.unlink()

    return result


def _compute_go_sync_stamp_from_scan(
    root: Path,
    config: SyncConfig,
    scan: WorkspaceScan,
) -> str:
    """Compute a hermetic SHA-256 stamp of all Gazelle Go/proto inputs and outputs."""
    h = hashlib.sha256()
    h.update(f"version:{_GO_SYNC_STAMP_VERSION}\0".encode("utf-8"))

    # 1. go.mod and go_repo_config (captures module deps + bazel.toml [go.repo_naming_conventions])
    go_mod_path = root / "go.mod"
    if go_mod_path.is_file():
        h.update(b"go_mod\0" + go_mod_path.read_bytes() + b"\0")
    repo_cfg = render_go_repo_config(
        root, naming_conventions=config.go_repo_naming_conventions
    )
    h.update(b"go_repo_config\0" + (repo_cfg or "").encode("utf-8") + b"\0")

    # 2. [go.packages] overrides in bazel.toml and go_overrides.py implementation
    overrides_json = json.dumps(
        config.go_packages, sort_keys=True, separators=(",", ":")
    )
    h.update(b"go_packages\0" + overrides_json.encode("utf-8") + b"\0")
    go_overrides_src = root / "bazel/sync/go_overrides.py"
    if go_overrides_src.is_file():
        h.update(b"go_overrides_py\0" + go_overrides_src.read_bytes() + b"\0")

    # 3. Non-ephemeral BUILD files: full bytes in Go/proto dirs, # gazelle: directives elsewhere
    h.update(b"directives\0")
    for rel_path in sorted(scan.build_files - scan.gazelle_go_files):
        full_path = root / rel_path
        rel_dir = Path(rel_path).parent.as_posix()
        if rel_dir == ".":
            rel_dir = ""
        try:
            raw = full_path.read_bytes()
        except OSError:
            continue
        if rel_dir in scan.go_source_dirs:
            h.update(b"B:" + rel_path.encode("utf-8") + b"\0" + raw + b"\0")
        else:
            directives = [
                line.strip()
                for line in raw.splitlines()
                if line.lstrip().startswith(b"# gazelle:")
            ]
            if directives:
                h.update(
                    b"D:"
                    + rel_path.encode("utf-8")
                    + b"\0"
                    + b"\n".join(directives)
                    + b"\0"
                )

    # 4. Every *.go and *.proto source file (path + full content)
    h.update(b"sources\0")
    for rel_path in sorted(scan.go_source_files):
        full_path = root / rel_path
        try:
            raw = full_path.read_bytes()
        except OSError:
            continue
        h.update(rel_path.encode("utf-8") + b"\0" + raw + b"\0")

    # 5. Every existing ephemeral Gazelle Go BUILD file (path + full content)
    h.update(b"gazelle_go_builds\0")
    for rel_path in sorted(scan.gazelle_go_files):
        full_path = root / rel_path
        try:
            raw = full_path.read_bytes()
        except OSError:
            continue
        h.update(rel_path.encode("utf-8") + b"\0" + raw + b"\0")

    return h.hexdigest()


def compute_go_sync_stamp(
    workspace: Path,
    *,
    config_path: Path | None = None,
) -> str:
    """Compute a hermetic SHA-256 stamp of all Gazelle Go/proto inputs and outputs."""
    root = workspace.resolve()
    config = load_config(root, config_path=config_path)
    scan = scan_workspace(root)
    return _compute_go_sync_stamp_from_scan(root, config, scan)


def _compute_go_sync_state(
    root: Path,
    config: SyncConfig,
    scan: WorkspaceScan,
) -> dict[str, object]:
    dir_sources = _group_go_source_files_by_dir(scan.go_source_files)
    packages: dict[str, str] = {}
    for pkg_dir, table in sorted(config.go_packages.items()):
        build_rel = f"{pkg_dir}/BUILD"
        if build_rel not in scan.gazelle_go_files:
            continue
        pkg_hash = _compute_go_override_package_hash(
            root, pkg_dir, table, dir_sources.get(pkg_dir, ())
        )
        if pkg_hash is not None:
            packages[pkg_dir] = pkg_hash
    return {
        "version": _GO_SYNC_STAMP_VERSION,
        "stamp": _compute_go_sync_stamp_from_scan(root, config, scan),
        "global": _compute_go_global_stamp(root, config, scan),
        "go_dir_packages": _collect_go_dir_packages(root, scan),
        "packages": packages,
    }


def go_sync_stamp_matches(
    workspace: Path,
    *,
    config_path: Path | None = None,
) -> bool:
    """Return True when GO_SYNC_STAMP_PATH exists and matches current Go/proto state."""
    root = workspace.resolve()
    recorded = _load_go_sync_state(root)
    if recorded is None:
        return False
    return recorded["stamp"] == compute_go_sync_stamp(root, config_path=config_path)


def write_go_sync_stamp(
    workspace: Path,
    *,
    config_path: Path | None = None,
) -> str:
    """Write the current Go/proto sync stamp (no-op write when unchanged)."""
    root = workspace.resolve()
    config = load_config(root, config_path=config_path)
    scan = scan_workspace(root)
    state = _compute_go_sync_state(root, config, scan)
    stamp = state["stamp"]
    assert isinstance(stamp, str)
    stamp_file = root / GO_SYNC_STAMP_PATH
    desired = (json.dumps(state, sort_keys=True, separators=(",", ":")) + "\n").encode(
        "utf-8"
    )
    if stamp_file.is_file() and stamp_file.read_bytes() == desired:
        return stamp
    stamp_file.parent.mkdir(parents=True, exist_ok=True)
    stamp_file.write_bytes(desired)
    return stamp


def format_report(result: SyncResult) -> str:
    """Format a human-readable report for CLI output."""
    lines: list[str] = []

    if result.unlisted_build_files:
        lines.append(
            "Closed-world error: manual BUILD files not listed in "
            "bazel.toml [sync].allow_manual_build_files:"
        )
        for path in result.unlisted_build_files:
            lines.append(f"  + {path}")

    if result.missing_allowlist_entries:
        lines.append(
            "Closed-world error: bazel.toml [sync].allow_manual_build_files "
            "lists paths that do not exist on disk:"
        )
        for path in result.missing_allowlist_entries:
            lines.append(f"  - {path}")

    if result.overlapping_allowlist_entries:
        lines.append(
            "Closed-world error: bazel.toml [sync].allow_manual_build_files "
            "must not include bazel-sync generated files:"
        )
        for path in result.overlapping_allowlist_entries:
            lines.append(f"  ! {path}")

    if result.check_only:
        if result.created:
            lines.append("Generated files missing (run ./bazel/sync/bazel-sync):")
            for path in result.created:
                lines.append(f"  missing: {path}")
        if result.updated:
            lines.append("Generated files out of date (run ./bazel/sync/bazel-sync):")
            for path in result.updated:
                lines.append(f"  outdated: {path}")
        if result.deleted:
            lines.append("Stale generated files present (run ./bazel/sync/bazel-sync):")
            for path in result.deleted:
                lines.append(f"  stale: {path}")
        if result.ok:
            lines.append(
                f"bazel-sync: ok ({len(result.unchanged)} generated files up to date)"
            )
    else:
        if result.ok:
            if result.up_to_date:
                lines.append(
                    f"bazel-sync: up to date ({len(result.unchanged)} generated files)"
                )
            else:
                lines.append(
                    "bazel-sync: "
                    f"created {len(result.created)}, "
                    f"updated {len(result.updated)}, "
                    f"deleted {len(result.deleted)}, "
                    f"unchanged {len(result.unchanged)}"
                )

    return "\n".join(lines)


def resolve_workspace(explicit: str | None) -> Path:
    """Resolve the workspace root from flag, Bazel env, script location, or cwd."""
    if explicit:
        return Path(explicit).resolve()

    env_workspace = os.environ.get("BUILD_WORKSPACE_DIRECTORY")
    if env_workspace:
        return Path(env_workspace).resolve()

    script_repo_root = Path(__file__).resolve().parents[2]
    if (script_repo_root / DEFAULT_CONFIG_FILE).is_file():
        return script_repo_root

    cwd = Path.cwd().resolve()
    for candidate in (cwd, *cwd.parents):
        if (candidate / DEFAULT_CONFIG_FILE).is_file() or (candidate / ".git").exists():
            return candidate

    return script_repo_root


def build_parser() -> argparse.ArgumentParser:
    """Build the CLI argument parser for bazel-sync."""
    parser = argparse.ArgumentParser(
        prog="bazel-sync",
        description="Synchronize generated Bazel files and enforce closed-world BUILD ownership.",
    )
    parser.add_argument(
        "--check",
        action="store_true",
        help="Verify generated files and closed-world BUILD allowlist without modifying disk.",
    )
    parser.add_argument(
        "--workspace",
        default=None,
        help="Override repository workspace root path.",
    )
    parser.add_argument(
        "--seed-go",
        action="store_true",
        help="Delete stale or dirty ephemeral Go BUILD files and sync generated Bazel files before Gazelle.",
    )
    parser.add_argument(
        "--print-gazelle-dirs",
        action="store_true",
        help="With --seed-go, print the Gazelle update plan (full, skip, or dirs) to stdout and the report to stderr.",
    )
    parser.add_argument(
        "--post-gazelle",
        action="store_true",
        help="Stamp newly generated pure Go BUILD files, clean stale ones, and sync generated files.",
    )
    parser.add_argument(
        "--check-go-stamp",
        action="store_true",
        help="Sync non-Go generated files and exit 0 only when the hermetic Go sync stamp matches.",
    )
    parser.add_argument(
        "--write-go-stamp",
        action="store_true",
        help="Write the hermetic Go sync stamp after a successful --post-gazelle run.",
    )
    return parser


def main(argv: Sequence[str] | None = None) -> int:
    """CLI entrypoint returning process exit status."""
    parser = build_parser()
    args = parser.parse_args(list(argv) if argv is not None else None)
    if args.check and (
        args.seed_go
        or args.post_gazelle
        or args.check_go_stamp
        or args.write_go_stamp
        or args.print_gazelle_dirs
    ):
        print(
            "bazel-sync: error: --check cannot be combined with --seed-go, "
            "--post-gazelle, --check-go-stamp, --write-go-stamp, or --print-gazelle-dirs",
            file=sys.stderr,
        )
        return 2
    if args.check_go_stamp and (
        args.seed_go or args.post_gazelle or args.print_gazelle_dirs
    ):
        print(
            "bazel-sync: error: --check-go-stamp cannot be combined with "
            "--seed-go, --post-gazelle, or --print-gazelle-dirs",
            file=sys.stderr,
        )
        return 2
    if args.print_gazelle_dirs and (not args.seed_go or args.post_gazelle):
        print(
            "bazel-sync: error: --print-gazelle-dirs requires --seed-go without --post-gazelle",
            file=sys.stderr,
        )
        return 2

    workspace = resolve_workspace(args.workspace)

    try:
        if args.check_go_stamp:
            result = sync_workspace(workspace, check=False)
            if not result.ok or not go_sync_stamp_matches(workspace):
                return 1
            report = format_report(result)
            if report:
                print(report, file=sys.stdout)
            return 0

        result = sync_workspace(
            workspace,
            check=args.check,
            seed_go=args.seed_go,
            post_gazelle=args.post_gazelle,
        )
        if args.write_go_stamp and result.ok:
            write_go_sync_stamp(workspace)
    except (ConfigError, StarlarkParseError) as exc:
        print(f"bazel-sync: error: {exc}", file=sys.stderr)
        return 1

    report = format_report(result)
    if args.print_gazelle_dirs:
        if report:
            print(report, file=sys.stderr)
        if not result.ok:
            return 1
        print(result.gazelle_mode, file=sys.stdout)
        for rel_dir in result.gazelle_dirs:
            print(rel_dir, file=sys.stdout)
        return 0

    stream = sys.stdout if result.ok else sys.stderr
    if report:
        print(report, file=stream)
    return 0 if result.ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
