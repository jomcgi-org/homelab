"""AST-based Starlark BUILD scanner for OCI image and Helm chart push targets."""

from __future__ import annotations

import ast
from collections.abc import Iterable, Mapping
from dataclasses import dataclass
from pathlib import Path, PurePosixPath

IMAGE_MACRO_NAMES = frozenset({"go_image", "py3_image", "apko_image", "wolfi_image"})
RAW_PUSH_RULE_NAMES = frozenset({"oci_push"})
HELM_CHART_RULE_NAME = "helm_chart"
_PUSH_RULE_NAMES = (*IMAGE_MACRO_NAMES, *RAW_PUSH_RULE_NAMES, HELM_CHART_RULE_NAME)
PURE_GO_LOAD_SOURCES = frozenset({"@rules_go//go:def.bzl"})
PURE_GO_RULE_NAMES = frozenset({"go_library", "go_test", "go_binary"})


class StarlarkParseError(ValueError):
    """Raised when a BUILD file cannot be parsed as Starlark/Python AST."""


@dataclass(frozen=True)
class ImageTarget:
    """An OCI image push target and its paired OciImageInfo target."""

    push_label: str
    info_label: str


@dataclass(frozen=True)
class DiscoveredTargets:
    """Deterministically sorted push targets discovered across the workspace."""

    images: tuple[ImageTarget, ...]
    charts: tuple[str, ...]


def _package_prefix(rel_build_path: str) -> str:
    parent = PurePosixPath(rel_build_path).parent
    if parent == PurePosixPath("."):
        return "//"
    return f"//{parent.as_posix()}"


def _keyword_str(call: ast.Call, key: str) -> str | None:
    for kw in call.keywords:
        if (
            kw.arg == key
            and isinstance(kw.value, ast.Constant)
            and type(kw.value.value) is str
            and kw.value.value
        ):
            return kw.value.value
    return None


def _keyword_bool(call: ast.Call, key: str) -> bool | None:
    for kw in call.keywords:
        if (
            kw.arg == key
            and isinstance(kw.value, ast.Constant)
            and type(kw.value.value) is bool
        ):
            return kw.value.value
    return None


def parse_build_file(
    rel_build_path: str,
    source: str,
) -> tuple[list[ImageTarget], list[str]]:
    """Extract image and publishable Helm chart push targets from one BUILD file."""
    try:
        tree = ast.parse(source, filename=rel_build_path)
    except SyntaxError as exc:
        raise StarlarkParseError(
            f"failed to parse {rel_build_path}:{exc.lineno}: {exc.msg}"
        ) from exc

    pkg = _package_prefix(rel_build_path)
    images: list[ImageTarget] = []
    charts: list[str] = []

    # Most BUILD files name none of the rules, so there is no call to find.
    if not any(name in source for name in _PUSH_RULE_NAMES):
        return images, charts

    for node in ast.walk(tree):
        if not isinstance(node, ast.Call) or not isinstance(node.func, ast.Name):
            continue

        func_name = node.func.id
        if func_name in IMAGE_MACRO_NAMES:
            name = _keyword_str(node, "name")
            if name is not None:
                images.append(
                    ImageTarget(
                        push_label=f"{pkg}:{name}.push",
                        info_label=f"{pkg}:{name}.info",
                    )
                )
        elif func_name in RAW_PUSH_RULE_NAMES:
            name = _keyword_str(node, "name")
            if name is not None:
                base_name = name[:-5] if name.endswith(".push") else name
                images.append(
                    ImageTarget(
                        push_label=f"{pkg}:{name}",
                        info_label=f"{pkg}:{base_name}.info",
                    )
                )
        elif func_name == HELM_CHART_RULE_NAME:
            name = _keyword_str(node, "name")
            if name is not None and _keyword_bool(node, "publish") is True:
                charts.append(f"{pkg}:{name}.push")

    return images, charts


def discover_push_targets(
    workspace: Path,
    build_files: Iterable[str],
    extra_sources: Mapping[str, str] | None = None,
) -> DiscoveredTargets:
    """Scan supplied workspace BUILD files and in-memory generated BUILD sources."""
    images_by_push: dict[str, ImageTarget] = {}
    charts: set[str] = set()

    for rel_path in sorted(build_files):
        source = (workspace / rel_path).read_text(encoding="utf-8")
        file_images, file_charts = parse_build_file(rel_path, source)
        for image in file_images:
            images_by_push[image.push_label] = image
        charts.update(file_charts)

    if extra_sources:
        for rel_path in sorted(extra_sources):
            file_images, file_charts = parse_build_file(
                rel_path, extra_sources[rel_path]
            )
            for image in file_images:
                images_by_push[image.push_label] = image
            charts.update(file_charts)

    sorted_images = tuple(images_by_push[label] for label in sorted(images_by_push))
    sorted_charts = tuple(sorted(charts))
    return DiscoveredTargets(images=sorted_images, charts=sorted_charts)


def is_pure_go_build(source: str) -> bool:
    """Return True iff source has only @rules_go loads and go_library/go_test/go_binary rules."""
    try:
        tree = ast.parse(source)
    except SyntaxError:
        return False

    has_go_rule = False
    for stmt in tree.body:
        if not isinstance(stmt, ast.Expr) or not isinstance(stmt.value, ast.Call):
            return False
        call = stmt.value
        if not isinstance(call.func, ast.Name):
            return False
        func_name = call.func.id
        if func_name == "load":
            if (
                len(call.args) < 2
                or call.keywords
                or not isinstance(call.args[0], ast.Constant)
                or type(call.args[0].value) is not str
                or call.args[0].value not in PURE_GO_LOAD_SOURCES
            ):
                return False
            for arg in call.args[1:]:
                if (
                    not isinstance(arg, ast.Constant)
                    or type(arg.value) is not str
                    or arg.value not in PURE_GO_RULE_NAMES
                ):
                    return False
        elif func_name in PURE_GO_RULE_NAMES:
            has_go_rule = True
        else:
            return False

    return has_go_rule
