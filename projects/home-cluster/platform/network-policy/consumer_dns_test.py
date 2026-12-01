"""Render consumer releases with their Argo CD overrides and check DNS coverage."""

import os
from pathlib import Path
import subprocess
import sys

import pytest
import yaml

PROJECTS = (
    Path(os.environ["TEST_SRCDIR"]) / os.environ["TEST_WORKSPACE"] / "projects"
    if "TEST_SRCDIR" in os.environ
    else Path(__file__).resolve().parents[3]
)
PLATFORM = PROJECTS / "home-cluster/platform/network-policy"


def releases():
    for chart in sorted(PROJECTS.glob("*/chart/Chart.yaml")):
        deps = yaml.safe_load(chart.read_text()).get("dependencies", [])
        if any(dep["name"] == "factory-library" for dep in deps):
            apps = sorted((chart.parent.parent / "deploy").glob("application*.yaml"))
            assert apps, chart
            yield from apps


@pytest.mark.parametrize("app", list(releases()), ids=lambda path: str(path))
def test_release_dns(app):
    spec = yaml.safe_load(app.read_text())["spec"]
    helm = spec["source"]["helm"]
    namespace = spec["destination"]["namespace"]
    rendered = subprocess.check_output(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            helm["releaseName"],
            str(app.parent.parent / "chart"),
            "-n",
            namespace,
            "-f",
            "-",
            "--set-string",
            "image.digest=sha256:" + "0" * 64,
        ],
        input=yaml.safe_dump(helm.get("valuesObject", {})),
        text=True,
    )
    subprocess.run(
        [sys.executable, str(PLATFORM / "dns_preflight.py"), "--namespace", namespace],
        input=(PLATFORM / "resources/baseline.yaml").read_text() + "\n---\n" + rendered,
        text=True,
        check=True,
    )
