"""Read shared Helm manifests and isolate each caller's documents."""

import os
import re
import subprocess
import sys
import tempfile
from copy import deepcopy
from functools import cache
from pathlib import Path

from typing import Any

import yaml


@cache
def _manifest(profile: str) -> str:
    variable = (
        "VALUE_TEST_RENDER"
        if profile == "deploy"
        else "VALUE_TEST_RENDER_" + profile.upper()
    )
    if path := os.environ.get(variable):
        return Path(path).read_text()
    chart = Path(__file__).resolve().parent
    args = [
        str(chart / "render_profile.sh"),
        os.environ.get("HELM_BIN", "helm"),
        "/dev/stdout",
        str(chart),
        os.environ.get("DEPLOY_VALUES", str(chart.parent / "deploy/values.yaml")),
    ]
    if profile != "deploy":
        (override,) = (chart / "testdata/value-overrides").glob(profile + ".*")
        base_args = chart / "testdata/value-bases" / (profile.split("_")[0] + ".args")
        if base_args.is_file():
            args.append(str(base_args))
        args.append(str(override))
    if profile.startswith("scaling_"):
        with tempfile.TemporaryDirectory() as directory:
            base = Path(directory) / "values.yaml"
            subprocess.run(
                [
                    sys.executable,
                    str(chart / "prepare_autoscaling_values.py"),
                    args[4],
                    base,
                    Path(directory) / "concurrency.txt",
                ],
                check=True,
            )
            args[4] = str(base)
            return subprocess.run(
                args, capture_output=True, text=True, check=True
            ).stdout
    return subprocess.run(args, capture_output=True, text=True, check=True).stdout


def deploy_diagnostic(profile: str) -> str:
    """The stderr of a Helm invocation required to fail by its profile."""
    return _manifest(profile)


def deploy_manifest() -> str:
    return _manifest("deploy")


@cache
def _deploy_documents(profile: str) -> list[dict]:
    loader = getattr(yaml, "CSafeLoader", yaml.SafeLoader)
    return [doc for doc in yaml.load_all(_manifest(profile), Loader=loader) if doc]


def deploy_documents(profile: str = "deploy") -> list[dict]:
    return deepcopy(_deploy_documents(profile))


@cache
def _rendered_templates(binding: bool) -> dict[str, list[dict]]:
    templates = {}
    loader = getattr(yaml, "CSafeLoader", yaml.SafeLoader)
    for document in re.split(
        r"(?m)^---[ \t]*$", _manifest("binding" if binding else "deploy")
    ):
        source = re.match(r"\s*# Source: factory/templates/([^\n]+)\.yaml\n", document)
        if source:
            resource = yaml.load(document, Loader=loader)
            if resource:
                templates.setdefault(source[1], []).append(resource)
    return templates


def rendered_template(name: str, *, binding: bool = False) -> list[dict]:
    return deepcopy(_rendered_templates(binding)[name])


def _one(docs: list[dict[str, Any]], kind: str, name: str) -> dict[str, Any]:
    found = [d for d in docs if d["kind"] == kind and d["metadata"]["name"] == name]
    assert len(found) == 1, f"expected one {kind}/{name}, found {len(found)}"
    return found[0]


_CODER_ARM_AGENTS = [
    "homelab-codex-astra-high",
    "homelab-codex-astra-medium",
    "homelab-codex-sol-high",
    "homelab-codex-sol-medium",
]


def _in(docs: list[dict[str, Any]], kind: str, ns: str, name: str) -> dict[str, Any]:
    found = [
        d
        for d in docs
        if d["kind"] == kind
        and d["metadata"]["name"] == name
        and d["metadata"].get("namespace") == ns
    ]
    assert len(found) == 1, f"expected one {kind} {ns}/{name}, found {len(found)}"
    return found[0]
