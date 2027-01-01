# invariant: HOME-581-1
import os
import subprocess
from pathlib import Path

import pytest
import yaml


WORKSPACE = (
    Path(os.environ["TEST_SRCDIR"]) / os.environ["TEST_WORKSPACE"]
    if "TEST_SRCDIR" in os.environ
    else Path(__file__).resolve().parents[4]
)
FACTORY = WORKSPACE / "projects/home-cluster/platform"
CLASS = "factory-platform"


def test_platform_priority_class():
    docs = [
        doc
        for doc in yaml.safe_load_all(
            (FACTORY / "priority/priority-class.yaml").read_text()
        )
        if doc
    ]
    by_name = {doc["metadata"]["name"]: doc for doc in docs}
    assert set(by_name) == {
        CLASS,
        "workload-standard",
        "factory-delivery",
        "factory-elastic",
    }
    expected = {
        CLASS: (100000, "PreemptLowerPriority"),
        "workload-standard": (20000, "PreemptLowerPriority"),
        "factory-delivery": (10000, "PreemptLowerPriority"),
        "factory-elastic": (1000, "Never"),
    }
    for name, (value, policy) in expected.items():
        resource = by_name[name]
        assert resource["kind"] == "PriorityClass"
        assert resource["metadata"]["name"] == name
        assert resource["value"] == value
        assert resource["globalDefault"] is False
        assert resource["preemptionPolicy"] == policy
        annotations = resource["metadata"]["annotations"]
        assert annotations["argocd.argoproj.io/sync-wave"] == "-10"
        assert (
            annotations["argocd.argoproj.io/sync-options"] == "Prune=false,Delete=false"
        )


@pytest.mark.parametrize(
    "source,release,kind,name,path",
    [
        ("../../factory/db/resources/cluster.yaml", "", "Cluster", "factory-db", ""),
        (
            "garage/resources/garage.yaml",
            "",
            "StatefulSet",
            "garage-s3",
            "template.spec",
        ),
        ("authentik/chart", "authentik", "Cluster", "authentik-pg", ""),
        (
            "onepassword/chart",
            "connect",
            "Deployment",
            "onepassword-connect-operator",
            "template.spec",
        ),
        ("edge/chart", "edge", "Deployment", "envoy-gateway", "template.spec"),
        (
            "edge/chart",
            "edge",
            "EnvoyProxy",
            "edge",
            "provider.kubernetes.envoyDeployment.pod",
        ),
    ],
)
def test_platform_workload_priority(source, release, kind, name, path):
    source = FACTORY / source
    if release:
        command = [os.environ.get("HELM_BIN", "helm"), "template", release, str(source)]
        if release != "edge":
            command.extend(["-f", str(source / "values-factory.yaml")])
        manifests = subprocess.check_output(command, text=True)
    else:
        manifests = source.read_text()
    resources = {
        (doc["kind"], doc["metadata"]["name"]): doc
        for doc in yaml.safe_load_all(manifests)
        if doc
    }
    spec = resources[kind, name]["spec"]
    for field in filter(None, path.split(".")):
        spec = spec[field]
    assert spec["priorityClassName"] == CLASS
