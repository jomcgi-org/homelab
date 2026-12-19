"""Render bazel/images/BUILD and bazel/images/digests/BUILD."""

from __future__ import annotations

import json
from collections.abc import Sequence

from bazel.sync import GENERATED_HEADER
from bazel.sync.starlark import DiscoveredTargets

IMAGES_BUILD_PATH = "bazel/images/BUILD"
DIGESTS_BUILD_PATH = "bazel/images/digests/BUILD"


def _render_multirun(name: str, commands: Sequence[str]) -> list[str]:
    lines = [
        "multirun(",
        f"    name = {json.dumps(name)},",
    ]
    if commands:
        lines.append("    commands = [")
        for target in commands:
            lines.append(f"        {json.dumps(target)},")
        lines.append("    ],")
    else:
        lines.append("    commands = [],")
    lines.extend(
        [
            "    jobs = 0,",
            '    visibility = ["//visibility:public"],',
            ")",
        ]
    )
    return lines


def render_images_build(targets: DiscoveredTargets) -> str:
    """Return buildifier-canonical Starlark for bazel/images/BUILD."""
    all_commands = sorted(
        [image.push_label for image in targets.images] + list(targets.charts)
    )
    chart_commands = sorted(targets.charts)

    lines = [
        GENERATED_HEADER,
        "",
        'load("@rules_multirun//:defs.bzl", "multirun")',
        "",
        *_render_multirun("push_all", all_commands),
        "",
        *_render_multirun("push_charts", chart_commands),
    ]
    return "\n".join(lines) + "\n"


def render_digests_build(targets: DiscoveredTargets) -> str:
    """Return buildifier-canonical Starlark for bazel/images/digests/BUILD."""
    sorted_images = sorted(targets.images, key=lambda img: img.info_label)

    lines = [
        GENERATED_HEADER,
        "",
        'load("//bazel/tools/oci:digest_manifest.bzl", "oci_digest_manifest")',
        "",
        "oci_digest_manifest(",
        '    name = "manifest",',
    ]
    if sorted_images:
        lines.append("    images = {")
        for image in sorted_images:
            lines.append(
                f"        {json.dumps(image.info_label)}: {json.dumps(image.push_label)},"
            )
        lines.append("    },")
    else:
        lines.append("    images = {},")
    lines.extend(
        [
            '    visibility = ["//visibility:public"],',
            ")",
        ]
    )
    return "\n".join(lines) + "\n"
