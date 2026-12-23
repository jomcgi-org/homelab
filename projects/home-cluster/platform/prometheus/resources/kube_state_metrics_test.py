"""kube-state-metrics may read each custom resource that its config names, and
the alerts on these resources read the series that this config exports."""

from pathlib import Path
import re

import yaml

HERE = Path(__file__).parent
# The CRD gives kube-state-metrics the plural, which RBAC rules use.
PLURALS = {
    "Application": "applications",
    "Certificate": "certificates",
    "CloudflareDNS": "cloudflarednses",
    "CloudflareTunnel": "cloudflaretunnels",
    "Cluster": "clusters",
    "ETCDSnapshotFile": "etcdsnapshotfiles",
    "OnePasswordItem": "onepassworditems",
}
# The rule group that reads each prefix.
READERS = {
    "cert_manager": "certificates",
    "cfgate": "cfgate",
    "onepassword": "onepassword",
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


def test_each_group_reads_the_exported_series():
    exported = {
        f"{resource['metricNamePrefix']}_{metric['name']}"
        for resource in custom_resources()
        for metric in resource["metrics"]
    }
    for prefix, group in READERS.items():
        rules = yaml.safe_load((HERE / f"rules/home-cluster/{group}.yml").read_text())
        read = set(re.findall(rf"\b{prefix}_\w+", str(rules)))
        assert read == {name for name in exported if name.startswith(f"{prefix}_")}


def test_a_resource_without_a_status_is_not_ready():
    # A controller that is down writes no condition. Without nilIsZero the
    # resource then has no series, and its alert stays silent.
    gauges = [
        metric["each"]["gauge"]
        for resource in custom_resources()
        for metric in resource["metrics"]
        if metric["name"] == "ready"
    ]
    assert gauges
    assert all(gauge.get("nilIsZero") for gauge in gauges)
