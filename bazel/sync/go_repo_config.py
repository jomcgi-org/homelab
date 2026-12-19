"""Generate Gazelle -repo_config WORKSPACE from go.mod and MODULE.bazel."""

from __future__ import annotations

import re
from pathlib import Path

from bazel.sync import GENERATED_HEADER

GO_REPO_CONFIG_PATH = "bazel/generated.go_repo_config.WORKSPACE"

# Bzlmod modules whose Go import paths are mapped directly via module_name
# entries by Gazelle's go_deps extension.
_BZLMOD_GO_MODULES: tuple[tuple[str, str, str], ...] = (
    ("gazelle", "@gazelle+", "github.com/bazelbuild/bazel-gazelle"),
    ("rules_buf", "@rules_buf+", "github.com/bufbuild/rules_buf"),
    ("rules_go", "@rules_go+", "github.com/bazelbuild/rules_go"),
)

# Go module paths already covered by the @gazelle+ bzlmod entry above.
_SKIP_GO_MOD_PATHS = frozenset(
    {
        "github.com/bazelbuild/bazel-gazelle",
        "github.com/bazel-contrib/bazel-gazelle/v2",
    }
)

_MODULE_NAME_RE = re.compile(
    r'module\s*\([^)]*?\bname\s*=\s*"([^"]+)"',
    re.S,
)
_BAZEL_DEP_RE = re.compile(
    r'bazel_dep\s*\([^)]*?\bname\s*=\s*"([^"]+)"',
    re.S,
)


def importpath_to_bazel_repo_name(importpath: str) -> str:
    """Convert a Go module import path to Gazelle's Bazel repository name.

    Matches Gazelle's label.ImportPathToBazelRepoName: reverses DNS components
    of the first path segment when it contains '.', joins all segments with '_',
    and replaces non-alphanumeric characters with '_' in lowercase.
    """
    parts = importpath.split("/")
    domain = parts[0]
    rest = parts[1:]
    if "." in domain:
        domain_parts = list(reversed(domain.split(".")))
    else:
        domain_parts = [domain]
    joined = "_".join(domain_parts + rest)
    return re.sub(r"[^a-zA-Z0-9]", "_", joined).lower()


def parse_go_mod(path: Path) -> tuple[str | None, list[str]]:
    """Return (root_module_path, sorted_required_module_paths) from go.mod."""
    text = path.read_text(encoding="utf-8")
    root_module: str | None = None
    requires: set[str] = set()
    in_require_block = False

    for raw_line in text.splitlines():
        line = raw_line.split("//", 1)[0].strip()
        if not line:
            continue
        if in_require_block:
            if line == ")":
                in_require_block = False
                continue
            mod_path = line.split()[0].strip('"')
            if mod_path and mod_path not in _SKIP_GO_MOD_PATHS:
                requires.add(mod_path)
            continue
        if line.startswith("module "):
            tokens = line.split()
            if len(tokens) >= 2:
                root_module = tokens[1].strip('"')
        elif line.startswith("require (") or line == "require(":
            in_require_block = True
        elif line.startswith("require "):
            tokens = line.split()
            if len(tokens) >= 2:
                mod_path = tokens[1].strip('"')
                if mod_path and mod_path not in _SKIP_GO_MOD_PATHS:
                    requires.add(mod_path)

    return root_module, sorted(requires)


def _parse_module_bazel_info(path: Path) -> tuple[str | None, set[str]]:
    """Return (root_module_name, bazel_dep_names) from MODULE.bazel if present."""
    if not path.is_file():
        return None, set()
    text = path.read_text(encoding="utf-8")
    root_match = _MODULE_NAME_RE.search(text)
    root_name = root_match.group(1) if root_match else None
    deps = set(_BAZEL_DEP_RE.findall(text))
    return root_name, deps


def render_go_repo_config(
    workspace: Path,
    *,
    naming_conventions: dict[str, str] | None = None,
) -> str | None:
    """Render Gazelle -repo_config WORKSPACE for go.mod + MODULE.bazel.

    Returns None when the workspace has no go.mod file.
    """
    go_mod_path = workspace / "go.mod"
    if not go_mod_path.is_file():
        return None

    conventions = naming_conventions or {}
    root_go_mod, requires = parse_go_mod(go_mod_path)
    root_bzl_name, bazel_deps = _parse_module_bazel_info(workspace / "MODULE.bazel")

    bzlmod_entries: list[tuple[str, str, str]] = []
    for dep_name, repo_name, importpath in _BZLMOD_GO_MODULES:
        if dep_name in bazel_deps:
            bzlmod_entries.append((repo_name, importpath, dep_name))
    if root_bzl_name and root_go_mod:
        bzlmod_entries.append((f"@{root_bzl_name}", root_go_mod, root_bzl_name))
    bzlmod_entries.sort(key=lambda item: item[0])

    repo_entries: list[tuple[str, str, str | None]] = []
    for mod_path in requires:
        repo_name = importpath_to_bazel_repo_name(mod_path)
        naming = conventions.get(mod_path)
        repo_entries.append((repo_name, mod_path, naming))
    repo_entries.sort(key=lambda item: item[0])

    lines: list[str] = [GENERATED_HEADER, ""]
    for repo_name, importpath, mod_name in bzlmod_entries:
        lines.extend(
            [
                "go_repository(",
                f'    name = "{repo_name}",',
                f'    importpath = "{importpath}",',
                f'    module_name = "{mod_name}",',
                ")",
            ]
        )
    for repo_name, importpath, naming in repo_entries:
        lines.append("go_repository(")
        lines.append(f'    name = "{repo_name}",')
        if naming is not None:
            lines.append(f'    build_naming_convention = "{naming}",')
        lines.append(f'    importpath = "{importpath}",')
        lines.append(")")
    return "\n".join(lines) + "\n"
