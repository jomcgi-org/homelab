"""Checks that need the full checkout. A Bazel test sees only its declared files."""

import ast
from pathlib import Path
import sys

import yaml

from dns_preflight import inventory

POLICIES = {"CiliumNetworkPolicy", "CiliumClusterwideNetworkPolicy"}
API_PORTS = [{"ports": [{"port": "6443", "protocol": "TCP"}]}]
# Only these files may allow every DNS name. The two Home Assistant pods may reach
# every address on 443. baseline_policy_test.py pins each rule of the last folder.
ANY_NAME = (
    "home-assistant/resources/home-assistant.yaml",
    "home-assistant/resources/zigbee2mqtt.yaml",
    "home-cluster/platform/network-policy/resources/",
)


def check_api_ports(manifests, source):
    """Return the policies that allow the API server. Refuse any port but 6443."""
    names = []
    for doc in yaml.safe_load_all(manifests):
        if not isinstance(doc, dict) or doc.get("kind") not in POLICIES:
            continue
        for spec in [doc.get("spec", {}), *doc.get("specs", [])]:
            for rule in spec.get("egress", []):
                if "kube-apiserver" in rule.get("toEntities", []):
                    names.append(doc["metadata"]["name"])
                    if rule.get("toPorts") != API_PORTS:
                        raise ValueError(
                            f"{source}: {names[-1]} allows kube-apiserver on more than 6443/TCP"
                        )
    return names


def check_outside_names(manifests, source):
    """Refuse an outside name without a DNS rule, and a rule for every name."""
    docs = [doc for doc in yaml.safe_load_all(manifests) if isinstance(doc, dict)]
    missing = [
        row[:3]
        for row in inventory(docs, "", any_name=False)
        if row[3] == "missing"
        and (row[2] != "*" or not str(source).startswith(ANY_NAME))
    ]
    if missing:
        raise ValueError(f"{source}: name each DNS name of {missing}")


def check_static_policies(projects):
    """Return the manifests that allow the API server. Helm templates need a render."""
    checked = set()
    for path in projects.glob("**/*.yaml"):
        name = path.relative_to(projects)
        if "templates" not in name.parts:
            manifests = path.read_text()
            if "NetworkPolicy" in manifests:
                check_outside_names(manifests, name)
            if "kube-apiserver" in manifests and check_api_ports(manifests, name):
                checked.add(str(name))
    return checked


def releases(projects):
    """Yield the Applications of each chart that uses the factory library."""
    library = projects / "shared/helm/factory-library"
    for chart in sorted(projects.rglob("Chart.yaml")):
        if chart.is_relative_to(library):
            continue  # The library and its test chart have no Application.
        deps = yaml.safe_load(chart.read_text()).get("dependencies", [])
        if any(dep["name"] == "factory-library" for dep in deps):
            assert chart.parent.name == "chart", chart  # check_inputs uses it.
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
        project = app.parent.parent.relative_to(projects)
        expected.update(
            {f"//projects/{project}/chart", f"//projects/{project}/deploy:{app.name}"}
        )
    if declared != expected:
        raise ValueError(
            f"Missing inputs: {sorted(expected - declared)}; stale inputs: {sorted(declared - expected)}"
        )


if __name__ == "__main__":
    check_inputs(Path(sys.argv[1]))
    check_static_policies(Path(sys.argv[1]))
