"""Parse declarative py.toml manifests and render buildifier-canonical Python BUILD files."""

from __future__ import annotations

import ast
import json
import os
import re
import sys
from collections.abc import Iterable, Sequence
from dataclasses import dataclass
from pathlib import Path, PurePosixPath
from typing import Any

from bazel.sync import GENERATED_HEADER
from bazel.sync.config import ConfigError, parse_toml

PY_MANIFEST_FILENAME = "py.toml"
UV_LOCK_FILENAME = "uv.lock"

DEFAULT_VISIBILITY: tuple[str, ...] = ("//visibility:public",)

# Top-level import module -> normalized PyPI distribution name in uv.lock.
IMPORT_TO_DIST_ALIASES: dict[str, str] = {
    "PIL": "pillow",
    "bs4": "beautifulsoup4",
    "cv2": "opencv_python",
    "dateutil": "python_dateutil",
    "dotenv": "python_dotenv",
    "google": "protobuf",
    "grpc": "grpcio",
    "jwt": "pyjwt",
    "markdown_it": "markdown_it_py",
    "multipart": "python_multipart",
    "opentelemetry": "opentelemetry_api",
    "sklearn": "scikit_learn",
    "yaml": "pyyaml",
}

# Fallback stdlib top-level module names for Python < 3.10 where sys.stdlib_module_names is absent.
_FALLBACK_STDLIB_MODULES: frozenset[str] = frozenset(
    {
        "__future__",
        "abc",
        "aifc",
        "argparse",
        "array",
        "ast",
        "asynchat",
        "asyncio",
        "asyncore",
        "atexit",
        "audioop",
        "base64",
        "bdb",
        "binascii",
        "binhex",
        "bisect",
        "builtins",
        "bz2",
        "calendar",
        "cgi",
        "cgitb",
        "chunk",
        "cmath",
        "cmd",
        "code",
        "codecs",
        "codeop",
        "collections",
        "colorsys",
        "compileall",
        "concurrent",
        "configparser",
        "contextlib",
        "contextvars",
        "copy",
        "copyreg",
        "cProfile",
        "crypt",
        "csv",
        "ctypes",
        "curses",
        "dataclasses",
        "datetime",
        "dbm",
        "decimal",
        "difflib",
        "dis",
        "distutils",
        "doctest",
        "email",
        "encodings",
        "ensurepip",
        "enum",
        "errno",
        "faulthandler",
        "fcntl",
        "filecmp",
        "fileinput",
        "fnmatch",
        "formatter",
        "fractions",
        "ftplib",
        "functools",
        "gc",
        "getopt",
        "getpass",
        "gettext",
        "glob",
        "graphlib",
        "grp",
        "gzip",
        "hashlib",
        "heapq",
        "hmac",
        "html",
        "http",
        "imaplib",
        "imghdr",
        "imp",
        "importlib",
        "inspect",
        "io",
        "ipaddress",
        "itertools",
        "json",
        "keyword",
        "lib2to3",
        "linecache",
        "locale",
        "logging",
        "lzma",
        "mailbox",
        "mailcap",
        "marshal",
        "math",
        "mimetypes",
        "mmap",
        "modulefinder",
        "msilib",
        "msvcrt",
        "multiprocessing",
        "netrc",
        "nis",
        "nntplib",
        "numbers",
        "operator",
        "optparse",
        "os",
        "ossaudiodev",
        "parser",
        "pathlib",
        "pdb",
        "pickle",
        "pickletools",
        "pipes",
        "pkgutil",
        "platform",
        "plistlib",
        "poplib",
        "posix",
        "posixpath",
        "pprint",
        "profile",
        "pstats",
        "pty",
        "pwd",
        "py_compile",
        "pyclbr",
        "pydoc",
        "queue",
        "quopri",
        "random",
        "re",
        "readline",
        "reprlib",
        "resource",
        "rlcompleter",
        "runpy",
        "sched",
        "secrets",
        "select",
        "selectors",
        "shelve",
        "shlex",
        "shutil",
        "signal",
        "site",
        "smtpd",
        "smtplib",
        "sndhdr",
        "socket",
        "socketserver",
        "spwd",
        "sqlite3",
        "ssl",
        "stat",
        "statistics",
        "string",
        "stringprep",
        "struct",
        "subprocess",
        "sunau",
        "symbol",
        "symtable",
        "sys",
        "sysconfig",
        "syslog",
        "tabnanny",
        "tarfile",
        "telnetlib",
        "tempfile",
        "termios",
        "test",
        "textwrap",
        "threading",
        "time",
        "timeit",
        "tkinter",
        "token",
        "tokenize",
        "tomllib",
        "trace",
        "traceback",
        "tracemalloc",
        "tty",
        "turtle",
        "turtledemo",
        "types",
        "typing",
        "unicodedata",
        "unittest",
        "urllib",
        "uu",
        "uuid",
        "venv",
        "warnings",
        "wave",
        "weakref",
        "webbrowser",
        "winreg",
        "winsound",
        "wsgiref",
        "xdrlib",
        "xml",
        "xmlrpc",
        "zipapp",
        "zipfile",
        "zipimport",
        "zlib",
        "zoneinfo",
    }
)

_ALLOWED_TOP_LEVEL_KEYS = frozenset(
    {
        "name",
        "visibility",
        "imports",
        "extra_deps",
        "test_deps",
        "test_data",
        "test_env",
        "exclude",
        "binaries",
    }
)
_ALLOWED_BINARY_KEYS = frozenset({"name", "main", "deps", "data"})
_TARGET_NAME_RE = re.compile(r"^[A-Za-z0-9_.-]+$")


class PyTomlError(ConfigError):
    """Raised when a py.toml manifest, uv.lock, or Python source scan is invalid."""


@dataclass(frozen=True)
class PyBinarySpec:
    """One [[binaries]] entry in py.toml."""

    name: str
    main: str
    deps: tuple[str, ...] = ()
    data: tuple[str, ...] = ()


@dataclass(frozen=True)
class PyManifest:
    """Validated declarative Python package specification loaded from py.toml."""

    rel_manifest_path: str
    name: str
    visibility: tuple[str, ...]
    imports: tuple[str, ...]
    extra_deps: tuple[str, ...]
    test_deps: tuple[str, ...]
    test_data: tuple[str, ...]
    test_env: tuple[tuple[str, str], ...]
    exclude: tuple[str, ...]
    binaries: tuple[PyBinarySpec, ...]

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


@dataclass(frozen=True)
class PyBinaryTarget:
    """Resolved py_venv_binary target ready to render."""

    name: str
    main: str
    deps: tuple[str, ...]
    data: tuple[str, ...]


@dataclass(frozen=True)
class PyTestTarget:
    """Resolved py_test target ready to render."""

    name: str
    src: str
    deps: tuple[str, ...]
    data: tuple[str, ...]
    env: tuple[tuple[str, str], ...]


@dataclass(frozen=True)
class ResolvedPyPackage:
    """Fully resolved Python targets for a directory containing py.toml."""

    manifest: PyManifest
    library_srcs: tuple[str, ...]
    library_deps: tuple[str, ...]
    binaries: tuple[PyBinaryTarget, ...]
    tests: tuple[PyTestTarget, ...]


def normalize_pip_name(name: str) -> str:
    """Normalize a Python package or distribution name to @pip// label form."""
    return re.sub(r"[-_.]+", "_", name.strip()).lower()


def stdlib_module_names() -> frozenset[str]:
    """Return top-level Python standard library module names."""
    names = getattr(sys, "stdlib_module_names", None)
    if names is not None:
        return frozenset(names) | frozenset(sys.builtin_module_names)
    return _FALLBACK_STDLIB_MODULES | frozenset(sys.builtin_module_names)


def parse_uv_lock_packages(
    raw_text: str, *, source: str = UV_LOCK_FILENAME
) -> frozenset[str]:
    """Extract normalized PyPI distribution names from uv.lock content."""
    try:
        data = parse_toml(raw_text)
    except ConfigError as exc:
        raise PyTomlError(f"failed to parse {source}: {exc}") from exc

    raw_packages = data.get("package", [])
    if not isinstance(raw_packages, list):
        raise PyTomlError(f"{source}: expected [[package]] array of tables")

    packages: set[str] = set()
    for entry in raw_packages:
        if not isinstance(entry, dict):
            continue
        pkg_source = entry.get("source")
        if isinstance(pkg_source, dict) and (
            "virtual" in pkg_source or "editable" in pkg_source
        ):
            continue
        name = entry.get("name")
        if isinstance(name, str) and name.strip():
            packages.add(normalize_pip_name(name))
    return frozenset(packages)


def load_uv_lock_packages(workspace: Path) -> frozenset[str]:
    """Read workspace/uv.lock and return all normalized external package names."""
    lock_path = workspace / UV_LOCK_FILENAME
    if not lock_path.is_file():
        return frozenset()
    try:
        raw_text = lock_path.read_text(encoding="utf-8")
    except OSError as exc:
        raise PyTomlError(f"failed to read {UV_LOCK_FILENAME}: {exc}") from exc
    return parse_uv_lock_packages(raw_text, source=UV_LOCK_FILENAME)


def extract_imported_modules(
    source_text: str, *, filename: str = "<string>"
) -> frozenset[str]:
    """Parse Python source via ast and return top-level non-relative imported module names."""
    try:
        tree = ast.parse(source_text, filename=filename)
    except SyntaxError as exc:
        raise PyTomlError(
            f"{filename}: syntax error while scanning imports: {exc}"
        ) from exc

    modules: set[str] = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            for alias in node.names:
                top = alias.name.split(".", 1)[0]
                if top:
                    modules.add(top)
        elif isinstance(node, ast.ImportFrom):
            if node.level > 0 or not node.module:
                continue
            top = node.module.split(".", 1)[0]
            if top:
                modules.add(top)
    return frozenset(modules)


def resolve_pip_deps(
    imported_modules: Iterable[str],
    *,
    uv_packages: frozenset[str],
    local_modules: frozenset[str] = frozenset(),
    stdlib_modules: frozenset[str] | None = None,
) -> tuple[str, ...]:
    """Resolve top-level imports against uv.lock packages into sorted @pip// labels."""
    stdlib = stdlib_modules if stdlib_modules is not None else stdlib_module_names()
    resolved: set[str] = set()

    for mod in imported_modules:
        if mod in stdlib or mod in local_modules:
            continue
        alias = IMPORT_TO_DIST_ALIASES.get(mod) or IMPORT_TO_DIST_ALIASES.get(
            mod.lower()
        )
        if alias is not None:
            norm_alias = normalize_pip_name(alias)
            if norm_alias in uv_packages:
                resolved.add(f"@pip//{norm_alias}")
                continue
        norm_mod = normalize_pip_name(mod)
        if norm_mod in uv_packages:
            resolved.add(f"@pip//{norm_mod}")

    return tuple(sorted(resolved, key=_bazel_label_sort_key))


def _require_non_empty_str(raw: object, *, field: str, source: str) -> str:
    if not isinstance(raw, str) or not raw.strip():
        raise PyTomlError(f"{source}: {field} must be a non-empty string")
    return raw


def _validate_str_list(raw: object, *, field: str, source: str) -> tuple[str, ...]:
    if not isinstance(raw, list):
        raise PyTomlError(f"{source}: {field} must be a list of strings")
    items: list[str] = []
    for index, entry in enumerate(raw):
        if not isinstance(entry, str) or not entry.strip():
            raise PyTomlError(f"{source}: {field}[{index}] must be a non-empty string")
        items.append(entry)
    return tuple(items)


def _validate_local_filename(raw: object, *, field: str, source: str) -> str:
    name = _require_non_empty_str(raw, field=field, source=source)
    if "/" in name or "\\" in name or name in (".", ".."):
        raise PyTomlError(
            f"{source}: {field} must be a plain filename in the same directory, got {name!r}"
        )
    return name


def _default_package_name(rel_manifest_path: str) -> str:
    parent = PurePosixPath(rel_manifest_path).parent
    if parent == PurePosixPath(".") or not parent.name:
        return "root"
    return parent.name


def parse_py_manifest(raw_text: str, rel_manifest_path: str) -> PyManifest:
    """Parse and validate a py.toml document without reading sibling files."""
    try:
        data: dict[str, Any] = parse_toml(raw_text)
    except ConfigError as exc:
        raise PyTomlError(f"failed to parse {rel_manifest_path}: {exc}") from exc

    unknown_top = sorted(set(data) - _ALLOWED_TOP_LEVEL_KEYS)
    if unknown_top:
        raise PyTomlError(
            f"{rel_manifest_path}: unknown top-level keys: {', '.join(unknown_top)}"
        )

    default_name = _default_package_name(rel_manifest_path)
    name = _require_non_empty_str(
        data.get("name", default_name), field="name", source=rel_manifest_path
    )
    if not _TARGET_NAME_RE.match(name):
        raise PyTomlError(f"{rel_manifest_path}: invalid Bazel target name {name!r}")

    visibility = DEFAULT_VISIBILITY
    if "visibility" in data:
        visibility = _validate_str_list(
            data["visibility"], field="visibility", source=rel_manifest_path
        )

    imports: tuple[str, ...] = ()
    if "imports" in data:
        imports = _validate_str_list(
            data["imports"], field="imports", source=rel_manifest_path
        )

    extra_deps: tuple[str, ...] = ()
    if "extra_deps" in data:
        extra_deps = _validate_str_list(
            data["extra_deps"], field="extra_deps", source=rel_manifest_path
        )

    test_deps: tuple[str, ...] = ()
    if "test_deps" in data:
        test_deps = _validate_str_list(
            data["test_deps"], field="test_deps", source=rel_manifest_path
        )

    test_data: tuple[str, ...] = ()
    if "test_data" in data:
        test_data = _validate_str_list(
            data["test_data"], field="test_data", source=rel_manifest_path
        )

    test_env_items: list[tuple[str, str]] = []
    if "test_env" in data:
        raw_env = data["test_env"]
        if not isinstance(raw_env, dict):
            raise PyTomlError(f"{rel_manifest_path}: test_env must be a table")
        for key in sorted(raw_env):
            val = raw_env[key]
            if not isinstance(key, str) or not key:
                raise PyTomlError(
                    f"{rel_manifest_path}: test_env keys must be non-empty strings"
                )
            if not isinstance(val, str):
                raise PyTomlError(
                    f"{rel_manifest_path}: test_env.{key} must be a string, got {val!r}"
                )
            test_env_items.append((key, val))

    exclude: tuple[str, ...] = ()
    if "exclude" in data:
        raw_exclude = _validate_str_list(
            data["exclude"], field="exclude", source=rel_manifest_path
        )
        exclude = tuple(
            _validate_local_filename(
                item, field=f"exclude[{idx}]", source=rel_manifest_path
            )
            for idx, item in enumerate(raw_exclude)
        )

    binaries: list[PyBinarySpec] = []
    if "binaries" in data:
        raw_binaries = data["binaries"]
        if not isinstance(raw_binaries, list):
            raise PyTomlError(
                f"{rel_manifest_path}: [[binaries]] must be an array of tables"
            )
        seen_bin_names: set[str] = set()
        for idx, raw_bin in enumerate(raw_binaries):
            prefix = f"binaries[{idx}]"
            if not isinstance(raw_bin, dict):
                raise PyTomlError(f"{rel_manifest_path}: {prefix} must be a table")
            unknown_bin = sorted(set(raw_bin) - _ALLOWED_BINARY_KEYS)
            if unknown_bin:
                raise PyTomlError(
                    f"{rel_manifest_path}: unknown keys in {prefix}: {', '.join(unknown_bin)}"
                )
            if "name" not in raw_bin:
                raise PyTomlError(f"{rel_manifest_path}: {prefix}.name is required")
            if "main" not in raw_bin:
                raise PyTomlError(f"{rel_manifest_path}: {prefix}.main is required")
            bin_name = _require_non_empty_str(
                raw_bin["name"], field=f"{prefix}.name", source=rel_manifest_path
            )
            if not _TARGET_NAME_RE.match(bin_name):
                raise PyTomlError(
                    f"{rel_manifest_path}: invalid Bazel target name {bin_name!r} in {prefix}.name"
                )
            if bin_name in seen_bin_names:
                raise PyTomlError(
                    f"{rel_manifest_path}: duplicate binary target name {bin_name!r}"
                )
            seen_bin_names.add(bin_name)
            bin_main = _validate_local_filename(
                raw_bin["main"], field=f"{prefix}.main", source=rel_manifest_path
            )
            if not bin_main.endswith(".py"):
                raise PyTomlError(
                    f"{rel_manifest_path}: {prefix}.main must be a .py file, got {bin_main!r}"
                )
            bin_deps = (
                _validate_str_list(
                    raw_bin["deps"], field=f"{prefix}.deps", source=rel_manifest_path
                )
                if "deps" in raw_bin
                else ()
            )
            bin_data = (
                _validate_str_list(
                    raw_bin["data"], field=f"{prefix}.data", source=rel_manifest_path
                )
                if "data" in raw_bin
                else ()
            )
            binaries.append(
                PyBinarySpec(name=bin_name, main=bin_main, deps=bin_deps, data=bin_data)
            )

    return PyManifest(
        rel_manifest_path=rel_manifest_path,
        name=name,
        visibility=visibility,
        imports=imports,
        extra_deps=extra_deps,
        test_deps=test_deps,
        test_data=test_data,
        test_env=tuple(test_env_items),
        exclude=exclude,
        binaries=tuple(binaries),
    )


def _discover_local_modules(
    pkg_dir: Path, py_filenames: Sequence[str]
) -> frozenset[str]:
    """Return local sibling module and subpackage names in pkg_dir."""
    local: set[str] = set()
    for filename in py_filenames:
        stem = filename[:-3]
        if stem and stem != "__init__":
            local.add(stem)
    try:
        with os.scandir(pkg_dir) as entries:
            for entry in entries:
                if entry.is_dir(follow_symlinks=False) and not entry.name.startswith(
                    "."
                ):
                    if (Path(entry.path) / "__init__.py").is_file():
                        local.add(entry.name)
    except OSError:
        pass
    return frozenset(local)


def _merge_labels(labels: Iterable[str]) -> tuple[str, ...]:
    canonical = {_canonicalize_label(label) for label in labels}
    return tuple(sorted(canonical, key=_bazel_label_sort_key))


def load_py_package(
    workspace: Path,
    rel_manifest_path: str,
    *,
    uv_packages: frozenset[str],
) -> ResolvedPyPackage:
    """Read py.toml, inspect sibling .py files via AST, and resolve all Python targets."""
    full_path = workspace / rel_manifest_path
    try:
        raw_text = full_path.read_text(encoding="utf-8")
    except OSError as exc:
        raise PyTomlError(f"failed to read {rel_manifest_path}: {exc}") from exc

    manifest = parse_py_manifest(raw_text, rel_manifest_path)
    pkg_dir = full_path.parent

    all_py_files: list[str] = []
    try:
        with os.scandir(pkg_dir) as entries:
            for entry in entries:
                if entry.name.endswith(".py") and entry.is_file(follow_symlinks=False):
                    all_py_files.append(entry.name)
    except OSError as exc:
        raise PyTomlError(
            f"failed to scan directory for {rel_manifest_path}: {exc}"
        ) from exc
    all_py_files.sort()

    for binary in manifest.binaries:
        if binary.main not in all_py_files:
            raise PyTomlError(
                f"{rel_manifest_path}: binary {binary.name!r} main file {binary.main!r} "
                f"not found in {manifest.dir_relpath or '.'}"
            )

    excluded = frozenset(manifest.exclude)
    binary_mains = frozenset(binary.main for binary in manifest.binaries)
    local_modules = _discover_local_modules(pkg_dir, all_py_files)
    stdlib = stdlib_module_names()

    library_srcs = tuple(
        filename
        for filename in all_py_files
        if not filename.endswith("_test.py")
        and filename not in excluded
        and filename not in binary_mains
    )
    test_srcs = tuple(
        filename
        for filename in all_py_files
        if filename.endswith("_test.py") and filename not in excluded
    )

    if not library_srcs and not manifest.binaries and not test_srcs:
        raise PyTomlError(
            f"{rel_manifest_path}: no Python sources, tests, or binaries found in "
            f"{manifest.dir_relpath or '.'}"
        )

    # Validate target name uniqueness across library, binaries, and tests.
    used_names: set[str] = set()
    if library_srcs:
        used_names.add(manifest.name)
    for binary in manifest.binaries:
        if binary.name in used_names:
            raise PyTomlError(
                f"{rel_manifest_path}: binary target {binary.name!r} collides with "
                "another target in this package"
            )
        used_names.add(binary.name)
    for test_src in test_srcs:
        test_name = test_src[:-3]
        if test_name in used_names:
            raise PyTomlError(
                f"{rel_manifest_path}: test target {test_name!r} collides with "
                "another target in this package"
            )
        used_names.add(test_name)

    def _file_pip_deps(filename: str) -> tuple[str, ...]:
        rel_src = (
            f"{manifest.dir_relpath}/{filename}" if manifest.dir_relpath else filename
        )
        try:
            src_text = (pkg_dir / filename).read_text(encoding="utf-8")
        except OSError as exc:
            raise PyTomlError(f"failed to read {rel_src}: {exc}") from exc
        imported = extract_imported_modules(src_text, filename=rel_src)
        return resolve_pip_deps(
            imported,
            uv_packages=uv_packages,
            local_modules=local_modules,
            stdlib_modules=stdlib,
        )

    library_deps: tuple[str, ...] = ()
    if library_srcs:
        lib_dep_items: list[str] = list(manifest.extra_deps)
        for filename in library_srcs:
            lib_dep_items.extend(_file_pip_deps(filename))
        library_deps = _merge_labels(lib_dep_items)

    resolved_binaries: list[PyBinaryTarget] = []
    for binary in sorted(manifest.binaries, key=lambda item: item.name):
        bin_dep_items: list[str] = list(binary.deps)
        if library_srcs:
            bin_dep_items.append(f":{manifest.name}")
        bin_dep_items.extend(_file_pip_deps(binary.main))
        resolved_binaries.append(
            PyBinaryTarget(
                name=binary.name,
                main=binary.main,
                deps=_merge_labels(bin_dep_items),
                data=_merge_labels(binary.data),
            )
        )

    resolved_tests: list[PyTestTarget] = []
    test_data = _merge_labels(manifest.test_data)
    for test_src in test_srcs:
        test_name = test_src[:-3]
        test_dep_items: list[str] = list(manifest.test_deps)
        if library_srcs:
            test_dep_items.append(f":{manifest.name}")
        test_dep_items.extend(_file_pip_deps(test_src))
        resolved_tests.append(
            PyTestTarget(
                name=test_name,
                src=test_src,
                deps=_merge_labels(test_dep_items),
                data=test_data,
                env=manifest.test_env,
            )
        )

    return ResolvedPyPackage(
        manifest=manifest,
        library_srcs=library_srcs,
        library_deps=library_deps,
        binaries=tuple(resolved_binaries),
        tests=tuple(resolved_tests),
    )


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
    """Match buildifier's canonical sort order for Bazel label lists."""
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


def render_py_build(pkg: ResolvedPyPackage) -> str:
    """Render a buildifier-canonical BUILD file for a ResolvedPyPackage."""
    manifest = pkg.manifest
    has_library = bool(pkg.library_srcs)
    has_binaries = bool(pkg.binaries)
    has_tests = bool(pkg.tests)

    lines: list[str] = [
        GENERATED_HEADER,
        "# gazelle:ignore",
        "",
    ]

    # Buildifier-canonical load ordering: external @... sorted, then //... sorted.
    if has_library:
        lines.append('load("@aspect_rules_py//py:defs.bzl", "py_library")')
    if has_binaries:
        lines.append('load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")')
    if has_tests:
        lines.append('load("//bazel/tools/pytest:defs.bzl", "py_test")')

    visibility = _merge_labels(manifest.visibility) if manifest.visibility else ()
    imports = tuple(sorted(set(manifest.imports), key=_bazel_label_sort_key))

    # Buildifier canonical rule attribute ordering:
    # name, srcs, data, env, imports, main, visibility, deps.
    if has_library:
        lines.extend(
            [
                "",
                "py_library(",
                f"    name = {json.dumps(manifest.name)},",
                *_render_string_list_kwarg("srcs", pkg.library_srcs),
            ]
        )
        if imports:
            lines.extend(_render_string_list_kwarg("imports", imports))
        if visibility:
            lines.extend(_render_string_list_kwarg("visibility", visibility))
        if pkg.library_deps:
            lines.extend(_render_string_list_kwarg("deps", pkg.library_deps))
        lines.append(")")

    for binary in pkg.binaries:
        lines.extend(
            [
                "",
                "py_venv_binary(",
                f"    name = {json.dumps(binary.name)},",
                *_render_string_list_kwarg("srcs", [binary.main]),
            ]
        )
        if binary.data:
            lines.extend(_render_string_list_kwarg("data", binary.data))
        if imports and not has_library:
            lines.extend(_render_string_list_kwarg("imports", imports))
        lines.append(f"    main = {json.dumps(binary.main)},")
        if visibility:
            lines.extend(_render_string_list_kwarg("visibility", visibility))
        if binary.deps:
            lines.extend(_render_string_list_kwarg("deps", binary.deps))
        lines.append(")")

    for test in pkg.tests:
        lines.extend(
            [
                "",
                "py_test(",
                f"    name = {json.dumps(test.name)},",
                *_render_string_list_kwarg("srcs", [test.src]),
            ]
        )
        if test.data:
            lines.extend(_render_string_list_kwarg("data", test.data))
        if test.env:
            lines.extend(_render_string_dict_kwarg("env", test.env))
        if imports and not has_library:
            lines.extend(_render_string_list_kwarg("imports", imports))
        if test.deps:
            lines.extend(_render_string_list_kwarg("deps", test.deps))
        lines.append(")")

    return "\n".join(lines) + "\n"
