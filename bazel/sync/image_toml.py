"""Parse declarative image.toml manifests and render buildifier-canonical BUILD files."""

from __future__ import annotations

import json
import re
from collections.abc import Sequence
from dataclasses import dataclass
from pathlib import Path, PurePosixPath
from typing import Any

from bazel.sync import GENERATED_HEADER
from bazel.sync.config import REPO_NAME_RE, ConfigError, parse_toml

IMAGE_MANIFEST_FILENAME = "image.toml"
APKO_CONFIG_FILENAME = "apko.yaml"
APKO_LOCK_FILENAME = "apko.lock.json"

ALLOWED_BASES = frozenset({"static", "busybox", "python3.13"})
DEFAULT_IMAGE_NAME = "image"
DEFAULT_BINARY_MODE = "0755"
DEFAULT_FILE_MODE = "0644"
GO_LINUX_AMD64_PLATFORM = "@rules_go//go/toolchain:linux_amd64"
MTREE_FIXED_EPOCH = 1672560000

_ALLOWED_TOP_LEVEL_KEYS = frozenset(
    {
        "name",
        "base",
        "repository",
        "entrypoint",
        "cmd",
        "workdir",
        "user",
        "build_test",
        "digest_visibility",
        "env",
        "system",
        "binaries",
        "files",
    }
)
_ALLOWED_SYSTEM_KEYS = frozenset({"packages", "lock_repo"})
_ALLOWED_ENTRY_KEYS = frozenset({"target", "dest", "mode"})

_TARGET_NAME_RE = re.compile(r"^[A-Za-z0-9_.-]+$")
_OCTAL_MODE_RE = re.compile(r"^[0-7]{3,4}$")


class ImageTomlError(ConfigError):
    """Raised when an image.toml manifest or its Tier 2 inputs are invalid."""


@dataclass(frozen=True)
class BinaryEntry:
    """A Go binary target transitioned to linux_amd64 and installed into the image."""

    target: str
    dest: str
    mode: str = DEFAULT_BINARY_MODE


@dataclass(frozen=True)
class FileEntry:
    """A non-transitioned file or target installed into the image."""

    target: str
    dest: str
    mode: str = DEFAULT_FILE_MODE


@dataclass(frozen=True)
class ImageManifest:
    """Validated declarative image specification loaded from image.toml."""

    rel_manifest_path: str
    name: str
    base: str
    repository: str | None
    entrypoint: tuple[str, ...] | None
    cmd: tuple[str, ...] | None
    workdir: str | None
    user: str | None
    build_test: bool
    digest_visibility: tuple[str, ...] | None
    env: tuple[tuple[str, str], ...]
    system_packages: tuple[str, ...]
    lock_repo: str | None
    binaries: tuple[BinaryEntry, ...]
    files: tuple[FileEntry, ...]

    @property
    def dir_relpath(self) -> str:
        parent = PurePosixPath(self.rel_manifest_path).parent
        if parent == PurePosixPath("."):
            return ""
        return parent.as_posix()

    @property
    def build_relpath(self) -> str:
        if not self.dir_relpath:
            return "BUILD"
        return f"{self.dir_relpath}/BUILD"

    @property
    def is_tier2(self) -> bool:
        return bool(self.system_packages)

    @property
    def apko_lock_label(self) -> str | None:
        if not self.is_tier2:
            return None
        if not self.dir_relpath:
            return f"//:{APKO_LOCK_FILENAME}"
        return f"//{self.dir_relpath}:{APKO_LOCK_FILENAME}"


def default_lock_repo(dir_relpath: str) -> str:
    """Derive a deterministic apko lock repository name from a directory path."""
    slug = re.sub(r"[^a-z0-9]+", "_", dir_relpath.lower()).strip("_")
    if not slug:
        slug = "root"
    return f"wolfi_{slug}_lock"


def _require_non_empty_str(raw: object, *, field: str, source: str) -> str:
    if not isinstance(raw, str) or not raw.strip():
        raise ImageTomlError(f"{source}: {field} must be a non-empty string")
    return raw


def _validate_str_list(
    raw: object,
    *,
    field: str,
    source: str,
    allow_empty_items: bool = False,
) -> tuple[str, ...]:
    if not isinstance(raw, list):
        raise ImageTomlError(f"{source}: {field} must be a list of strings")
    items: list[str] = []
    for index, entry in enumerate(raw):
        if not isinstance(entry, str) or (not allow_empty_items and not entry.strip()):
            raise ImageTomlError(
                f"{source}: {field}[{index}] must be a non-empty string"
            )
        items.append(entry)
    return tuple(items)


def _validate_dest(raw: object, *, field: str, source: str) -> str:
    dest = _require_non_empty_str(raw, field=field, source=source)
    if not dest.startswith("/") or dest == "/" or dest.endswith("/"):
        raise ImageTomlError(
            f"{source}: {field} must be an absolute file path (e.g. /usr/local/bin/app), got {dest!r}"
        )
    if any(ch.isspace() for ch in dest) or "\\" in dest:
        raise ImageTomlError(
            f"{source}: {field} must not contain whitespace or backslashes, got {dest!r}"
        )
    parts = PurePosixPath(dest).parts
    if ".." in parts or "." in parts:
        raise ImageTomlError(
            f"{source}: {field} must be a normalized path without '.' or '..', got {dest!r}"
        )
    return dest


def _validate_mode(raw: object, *, field: str, source: str) -> str:
    if not isinstance(raw, str) or not _OCTAL_MODE_RE.match(raw):
        raise ImageTomlError(
            f"{source}: {field} must be a 3- or 4-digit octal mode string (e.g. '0755'), got {raw!r}"
        )
    return raw


def _parse_entries(
    raw_entries: object,
    *,
    section: str,
    default_mode: str,
    source: str,
    seen_dests: set[str],
) -> list[tuple[str, str, str]]:
    if raw_entries is None:
        return []
    if not isinstance(raw_entries, list):
        raise ImageTomlError(f"{source}: [[{section}]] must be an array of tables")

    parsed: list[tuple[str, str, str]] = []
    for index, raw in enumerate(raw_entries):
        prefix = f"{section}[{index}]"
        if not isinstance(raw, dict):
            raise ImageTomlError(f"{source}: {prefix} must be a table")
        unknown = sorted(set(raw) - _ALLOWED_ENTRY_KEYS)
        if unknown:
            raise ImageTomlError(
                f"{source}: unknown keys in {prefix}: {', '.join(unknown)}"
            )
        if "target" not in raw:
            raise ImageTomlError(f"{source}: {prefix}.target is required")
        if "dest" not in raw:
            raise ImageTomlError(f"{source}: {prefix}.dest is required")

        target = _require_non_empty_str(
            raw["target"], field=f"{prefix}.target", source=source
        )
        dest = _validate_dest(raw["dest"], field=f"{prefix}.dest", source=source)
        if dest in seen_dests:
            raise ImageTomlError(
                f"{source}: duplicate destination path {dest!r} across binaries/files"
            )
        seen_dests.add(dest)
        mode = _validate_mode(
            raw.get("mode", default_mode), field=f"{prefix}.mode", source=source
        )
        parsed.append((target, dest, mode))
    return parsed


def parse_image_manifest(raw_text: str, rel_manifest_path: str) -> ImageManifest:
    """Parse and validate an image.toml document without checking sibling disk files."""
    try:
        data: dict[str, Any] = parse_toml(raw_text)
    except ConfigError as exc:
        raise ImageTomlError(f"failed to parse {rel_manifest_path}: {exc}") from exc

    unknown_top = sorted(set(data) - _ALLOWED_TOP_LEVEL_KEYS)
    if unknown_top:
        raise ImageTomlError(
            f"{rel_manifest_path}: unknown top-level keys: {', '.join(unknown_top)}"
        )

    name = _require_non_empty_str(
        data.get("name", DEFAULT_IMAGE_NAME), field="name", source=rel_manifest_path
    )
    if not _TARGET_NAME_RE.match(name):
        raise ImageTomlError(f"{rel_manifest_path}: invalid Bazel target name {name!r}")

    if "base" not in data:
        raise ImageTomlError(
            f"{rel_manifest_path}: 'base' is required (one of: {', '.join(sorted(ALLOWED_BASES))})"
        )
    base = _require_non_empty_str(data["base"], field="base", source=rel_manifest_path)
    if base not in ALLOWED_BASES:
        raise ImageTomlError(
            f"{rel_manifest_path}: unsupported base {base!r}; expected one of: {', '.join(sorted(ALLOWED_BASES))}"
        )

    repository: str | None = None
    if "repository" in data:
        repository = _require_non_empty_str(
            data["repository"], field="repository", source=rel_manifest_path
        )

    entrypoint: tuple[str, ...] | None = None
    if "entrypoint" in data:
        entrypoint = _validate_str_list(
            data["entrypoint"],
            field="entrypoint",
            source=rel_manifest_path,
            allow_empty_items=True,
        )

    cmd: tuple[str, ...] | None = None
    if "cmd" in data:
        cmd = _validate_str_list(
            data["cmd"],
            field="cmd",
            source=rel_manifest_path,
            allow_empty_items=True,
        )

    workdir: str | None = None
    if "workdir" in data:
        workdir = _require_non_empty_str(
            data["workdir"], field="workdir", source=rel_manifest_path
        )

    user: str | None = None
    if "user" in data:
        user = _require_non_empty_str(
            data["user"], field="user", source=rel_manifest_path
        )

    raw_build_test = data.get("build_test", False)
    if type(raw_build_test) is not bool:
        raise ImageTomlError(
            f"{rel_manifest_path}: build_test must be a boolean, got {raw_build_test!r}"
        )
    build_test = raw_build_test

    digest_visibility: tuple[str, ...] | None = None
    if "digest_visibility" in data:
        digest_visibility = _validate_str_list(
            data["digest_visibility"],
            field="digest_visibility",
            source=rel_manifest_path,
        )

    env_items: list[tuple[str, str]] = []
    if "env" in data:
        raw_env = data["env"]
        if not isinstance(raw_env, dict):
            raise ImageTomlError(f"{rel_manifest_path}: [env] must be a table")
        for key in sorted(raw_env):
            val = raw_env[key]
            if not isinstance(key, str) or not key:
                raise ImageTomlError(
                    f"{rel_manifest_path}: [env] keys must be non-empty strings"
                )
            if not isinstance(val, str):
                raise ImageTomlError(
                    f"{rel_manifest_path}: env.{key} must be a string, got {val!r}"
                )
            env_items.append((key, val))

    system_packages: tuple[str, ...] = ()
    lock_repo: str | None = None
    if "system" in data:
        raw_system = data["system"]
        if not isinstance(raw_system, dict):
            raise ImageTomlError(f"{rel_manifest_path}: [system] must be a table")
        unknown_system = sorted(set(raw_system) - _ALLOWED_SYSTEM_KEYS)
        if unknown_system:
            raise ImageTomlError(
                f"{rel_manifest_path}: unknown [system] keys: {', '.join(unknown_system)}"
            )
        if "packages" in raw_system:
            system_packages = _validate_str_list(
                raw_system["packages"],
                field="system.packages",
                source=rel_manifest_path,
            )
        if "lock_repo" in raw_system:
            raw_lock_repo = _require_non_empty_str(
                raw_system["lock_repo"],
                field="system.lock_repo",
                source=rel_manifest_path,
            )
            if not REPO_NAME_RE.match(raw_lock_repo):
                raise ImageTomlError(
                    f"{rel_manifest_path}: invalid system.lock_repo {raw_lock_repo!r}"
                )
            if not system_packages:
                raise ImageTomlError(
                    f"{rel_manifest_path}: system.lock_repo requires non-empty system.packages"
                )
            lock_repo = raw_lock_repo

    parent = PurePosixPath(rel_manifest_path).parent
    dir_relpath = "" if parent == PurePosixPath(".") else parent.as_posix()
    if system_packages and lock_repo is None:
        lock_repo = default_lock_repo(dir_relpath)

    seen_dests: set[str] = set()
    binaries = tuple(
        BinaryEntry(target=target, dest=dest, mode=mode)
        for target, dest, mode in _parse_entries(
            data.get("binaries"),
            section="binaries",
            default_mode=DEFAULT_BINARY_MODE,
            source=rel_manifest_path,
            seen_dests=seen_dests,
        )
    )
    files = tuple(
        FileEntry(target=target, dest=dest, mode=mode)
        for target, dest, mode in _parse_entries(
            data.get("files"),
            section="files",
            default_mode=DEFAULT_FILE_MODE,
            source=rel_manifest_path,
            seen_dests=seen_dests,
        )
    )

    return ImageManifest(
        rel_manifest_path=rel_manifest_path,
        name=name,
        base=base,
        repository=repository,
        entrypoint=entrypoint,
        cmd=cmd,
        workdir=workdir,
        user=user,
        build_test=build_test,
        digest_visibility=digest_visibility,
        env=tuple(env_items),
        system_packages=system_packages,
        lock_repo=lock_repo,
        binaries=binaries,
        files=files,
    )


def load_image_manifest(workspace: Path, rel_manifest_path: str) -> ImageManifest:
    """Read, validate, and verify disk prerequisites for an image.toml manifest."""
    full_path = workspace / rel_manifest_path
    try:
        raw_text = full_path.read_text(encoding="utf-8")
    except OSError as exc:
        raise ImageTomlError(f"failed to read {rel_manifest_path}: {exc}") from exc

    manifest = parse_image_manifest(raw_text, rel_manifest_path)

    if manifest.is_tier2:
        manifest_dir = full_path.parent
        missing = [
            filename
            for filename in (APKO_CONFIG_FILENAME, APKO_LOCK_FILENAME)
            if not (manifest_dir / filename).is_file()
        ]
        if missing:
            missing_list = ", ".join(missing)
            raise ImageTomlError(
                f"{rel_manifest_path}: Tier 2 image (non-empty [system].packages) "
                f"requires {missing_list} in {manifest.dir_relpath or '.'}"
            )

    return manifest


def _canonicalize_label(label: str) -> str:
    """Shorten labels the same way buildifier does (e.g. //a/b:b -> //a/b)."""
    if label.startswith("@") and "//" in label:
        repo_part, rest = label.split("//", 1)
        repo_name = repo_part[1:]
        if ":" in rest:
            pkg, target = rest.split(":", 1)
            if not pkg and target == repo_name:
                return repo_part
            if pkg and pkg.rsplit("/", 1)[-1] == target:
                return f"{repo_part}//{pkg}"
    elif label.startswith("//") and ":" in label[2:]:
        pkg, target = label[2:].split(":", 1)
        if pkg and pkg.rsplit("/", 1)[-1] == target:
            return f"//{pkg}"
    return label


def _bazel_label_sort_key(label: str) -> tuple[int, str, str, str]:
    """Match buildifier's canonical sort order for srcs label lists."""
    if label.startswith("@"):
        rest = label[1:]
        if "//" in rest:
            repo, remainder = rest.split("//", 1)
            pkg, target = (
                remainder.split(":", 1) if ":" in remainder else (remainder, "")
            )
            return (3, repo, pkg, target)
        return (3, rest, "", "")
    if label.startswith("//"):
        remainder = label[2:]
        pkg, target = remainder.split(":", 1) if ":" in remainder else (remainder, "")
        return (2, "", pkg, target)
    if label.startswith(":"):
        return (1, "", "", label[1:])
    return (0, "", label, "")


def _derive_binary_target_name(dest: str, used_names: set[str]) -> str:
    basename = PurePosixPath(dest).name
    stem = re.sub(r"[^a-z0-9]+", "_", basename.lower()).strip("_") or "bin"
    candidate = f"{stem}_amd64_bin"
    if candidate not in used_names:
        used_names.add(candidate)
        return candidate
    suffix = 2
    while True:
        numbered = f"{stem}_{suffix}_amd64_bin"
        if numbered not in used_names:
            used_names.add(numbered)
            return numbered
        suffix += 1


def _render_string_list_kwarg(key: str, values: Sequence[str]) -> list[str]:
    if not values:
        return [f"    {key} = [],"]
    if len(values) == 1:
        return [f"    {key} = [{json.dumps(values[0])}],"]
    return [
        f"    {key} = [",
        *(f"        {json.dumps(val)}," for val in values),
        "    ],",
    ]


def _render_string_dict_kwarg(
    key: str,
    items: Sequence[tuple[str, str]],
) -> list[str]:
    if not items:
        return [f"    {key} = {{}},"]
    return [
        f"    {key} = {{",
        *(f"        {json.dumps(k)}: {json.dumps(v)}," for k, v in items),
        "    },",
    ]


def render_image_build(manifest: ImageManifest) -> str:
    """Render a buildifier-canonical BUILD file for a validated ImageManifest."""
    has_layer = bool(manifest.binaries or manifest.files)
    layer_name = f"{manifest.name}_layer_amd64"

    lines: list[str] = [
        GENERATED_HEADER,
        "# gazelle:ignore",
        "",
    ]

    # Buildifier-canonical load ordering: external @... sorted, then //... sorted.
    if has_layer:
        lines.append('load("@aspect_bazel_lib//lib:tar.bzl", "tar")')
    if manifest.binaries:
        lines.append(
            'load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")'
        )
    lines.append('load("//bazel/tools/oci:wolfi_image.bzl", "wolfi_image")')

    used_names = {manifest.name, layer_name}
    layer_srcs: set[str] = set()
    mtree_entries: list[tuple[str, str]] = []

    for binary in manifest.binaries:
        bin_target_name = _derive_binary_target_name(binary.dest, used_names)
        src_label = _canonicalize_label(binary.target)
        lines.extend(
            [
                "",
                "platform_transition_filegroup(",
                f"    name = {json.dumps(bin_target_name)},",
                f"    srcs = [{json.dumps(src_label)}],",
                f"    target_platform = {json.dumps(GO_LINUX_AMD64_PLATFORM)},",
                ")",
            ]
        )
        local_ref = f":{bin_target_name}"
        layer_srcs.add(local_ref)
        mtree_entries.append(
            (
                binary.dest,
                f".{binary.dest} type=file content=$(execpath {local_ref}) "
                f"mode={binary.mode} uid=0 gid=0 time={MTREE_FIXED_EPOCH}",
            )
        )

    for file_entry in manifest.files:
        src_label = _canonicalize_label(file_entry.target)
        layer_srcs.add(src_label)
        mtree_entries.append(
            (
                file_entry.dest,
                f".{file_entry.dest} type=file content=$(execpath {src_label}) "
                f"mode={file_entry.mode} uid=0 gid=0 time={MTREE_FIXED_EPOCH}",
            )
        )

    if has_layer:
        sorted_srcs = sorted(layer_srcs, key=_bazel_label_sort_key)
        sorted_mtree = [
            line for _, line in sorted(mtree_entries, key=lambda item: item[0])
        ]
        lines.extend(
            [
                "",
                "tar(",
                f"    name = {json.dumps(layer_name)},",
                *_render_string_list_kwarg("srcs", sorted_srcs),
                *_render_string_list_kwarg("mtree", sorted_mtree),
                ")",
            ]
        )

    kwargs: dict[str, list[str]] = {}
    if manifest.is_tier2:
        kwargs["config"] = [f"    config = {json.dumps(APKO_CONFIG_FILENAME)},"]
        kwargs["contents"] = [
            f"    contents = {json.dumps(f'@{manifest.lock_repo}//:contents')},"
        ]
    else:
        kwargs["base"] = [
            f"    base = {json.dumps(f'//bazel/images/bases:{manifest.base}')},"
        ]

    if manifest.cmd is not None:
        kwargs["cmd"] = _render_string_list_kwarg("cmd", manifest.cmd)
    if manifest.digest_visibility is not None:
        kwargs["digest_visibility"] = _render_string_list_kwarg(
            "digest_visibility", manifest.digest_visibility
        )
    if manifest.build_test:
        kwargs["enable_build_test"] = ["    enable_build_test = True,"]
    if manifest.entrypoint is not None:
        kwargs["entrypoint"] = _render_string_list_kwarg(
            "entrypoint", manifest.entrypoint
        )
    if manifest.env:
        kwargs["env"] = _render_string_dict_kwarg("env", manifest.env)
    if manifest.repository is not None:
        kwargs["repository"] = [f"    repository = {json.dumps(manifest.repository)},"]
    if has_layer:
        kwargs["tars"] = _render_string_list_kwarg("tars", [f":{layer_name}"])
    if manifest.user is not None:
        kwargs["user"] = [f"    user = {json.dumps(manifest.user)},"]
    if manifest.workdir is not None:
        kwargs["workdir"] = [f"    workdir = {json.dumps(manifest.workdir)},"]

    lines.extend(
        [
            "",
            "wolfi_image(",
            f"    name = {json.dumps(manifest.name)},",
        ]
    )
    for key in sorted(kwargs):
        lines.extend(kwargs[key])
    lines.append(")")

    return "\n".join(lines) + "\n"
