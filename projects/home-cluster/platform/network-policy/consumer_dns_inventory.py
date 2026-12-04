"""Discover consumer releases and validate their Bazel inputs from a checkout."""

import ast
from pathlib import Path
import sys

import yaml


def releases(projects):
    for chart in sorted(projects.glob("*/chart/Chart.yaml")):
        deps = yaml.safe_load(chart.read_text()).get("dependencies", [])
        if any(dep["name"] == "factory-library" for dep in deps):
            apps = sorted((chart.parent.parent / "deploy").glob("application*.yaml"))
            assert apps, chart
            yield from apps


def check_inputs(projects):
    inventory_path = (
        projects / "home-cluster/platform/network-policy/consumer_dns_inputs.bzl"
    )
    inventory = ast.parse(inventory_path.read_text())
    declared = set(ast.literal_eval(inventory.body[-1].value))
    expected = set()
    for app in releases(projects):
        project = app.parent.parent.name
        expected.update(
            {f"//projects/{project}/chart", f"//projects/{project}/deploy:{app.name}"}
        )
    if declared != expected:
        raise ValueError(
            f"Missing inputs: {sorted(expected - declared)}; stale inputs: {sorted(declared - expected)}"
        )


if __name__ == "__main__":
    check_inputs(Path(sys.argv[1]))
