"""Render consumer releases with their Argo CD overrides and check DNS coverage."""

import os
from pathlib import Path
import subprocess
import sys

import pytest
import yaml

from consumer_dns_inventory import releases

PROJECTS = (
    Path(os.environ["TEST_SRCDIR"]) / os.environ["TEST_WORKSPACE"] / "projects"
    if "TEST_SRCDIR" in os.environ
    else Path(__file__).resolve().parents[3]
)
PLATFORM = PROJECTS / "home-cluster/platform/network-policy"


@pytest.mark.parametrize("app", list(releases(PROJECTS)), ids=lambda path: str(path))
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
    for policy in yaml.safe_load_all(rendered):
        if not policy or policy.get("kind") not in {
            "CiliumNetworkPolicy",
            "CiliumClusterwideNetworkPolicy",
        }:
            continue
        for policy_spec in policy.get("specs", [policy.get("spec", {})]):
            for rule in policy_spec.get("egress", []):
                entries = list(rule.get("toFQDNs", []))
                for port in rule.get("toPorts", []):
                    entries.extend(port.get("rules", {}).get("dns", []))
                assert all("matchPattern" not in entry for entry in entries), policy[
                    "metadata"
                ]["name"]
    subprocess.run(
        [sys.executable, str(PLATFORM / "dns_preflight.py"), "--namespace", namespace],
        input=(PLATFORM / "resources/baseline.yaml").read_text() + "\n---\n" + rendered,
        text=True,
        check=True,
    )
