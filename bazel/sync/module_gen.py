"""Render bazel/generated.MODULE.bazel from bazel.toml apko_locks."""

from __future__ import annotations

import json
from collections.abc import Mapping

from bazel.sync import GENERATED_HEADER


def render_generated_module(apko_locks: Mapping[str, str]) -> str:
    """Return buildifier-canonical Starlark for bazel/generated.MODULE.bazel."""
    if not apko_locks:
        return f"{GENERATED_HEADER}\n"

    sorted_locks = sorted(apko_locks.items())
    lines = [
        GENERATED_HEADER,
        "",
        'apko = use_extension("@rules_apko//apko:extensions.bzl", "apko")',
    ]

    for repo_name, lock_label in sorted_locks:
        lines.extend(
            [
                "apko.translate_lock(",
                f"    name = {json.dumps(repo_name)},",
                f"    lock = {json.dumps(lock_label)},",
                ")",
            ]
        )

    lines.append("use_repo(")
    lines.append("    apko,")
    for repo_name, _ in sorted_locks:
        lines.append(f"    {json.dumps(repo_name)},")
    lines.append(")")

    return "\n".join(lines) + "\n"
