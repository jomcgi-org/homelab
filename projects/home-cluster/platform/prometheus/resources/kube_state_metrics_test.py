"""kube-state-metrics may read each custom resource that its config names, and
the cfgate alert reads only series that this config exports."""

from pathlib import Path
import re

import yaml

HERE = Path(__file__).parent
# The CRD gives kube-state-metrics the plural, which RBAC rules use.
PLURALS = {
    "Application": "applications",
    "CloudflareDNS": "cloudflarednses",
    "CloudflareTunnel": "cloudflaretunnels",
    "Cluster": "clusters",
    "ETCDSnapshotFile": "etcdsnapshotfiles",
}


def custom_resources():
    config = yaml.safe_load((HERE / "kube-state-metrics-argocd.yaml").read_text())
    return config["spec"]["resources"]


def test_each_custom_resource_is_readable():
    (role,) = [
        doc
        for doc in yaml.safe_load_all((HERE / "kube-state-metrics.yaml").read_text())
        if doc["kind"] == "ClusterRole"
    ]
    granted = {
        (group, resource, verb)
        for rule in role["rules"]
        for group in rule["apiGroups"]
        for resource in rule["resources"]
        for verb in rule["verbs"]
    }
    for resource in custom_resources():
        kind = resource["groupVersionKind"]
        for verb in ("list", "watch"):
            assert (kind["group"], PLURALS[kind["kind"]], verb) in granted


def test_the_cfgate_rule_reads_exported_series():
    exported = {
        f"{resource['metricNamePrefix']}_{metric['name']}"
        for resource in custom_resources()
        for metric in resource["metrics"]
    }
    rules = yaml.safe_load((HERE / "rules/home-cluster/cfgate.yml").read_text())
    record = rules["groups"][0]["rules"][0]
    read = set(re.findall(r"cfgate_\w+", record["expr"]))
    assert read == {name for name in exported if name.startswith("cfgate_")}
