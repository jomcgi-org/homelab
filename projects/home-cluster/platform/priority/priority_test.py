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
    classes = list(
        yaml.safe_load_all((FACTORY / "priority/priority-class.yaml").read_text())
    )
    assert len(classes) == 5
    for resource, (name, value) in zip(
        classes,
        [
            ("factory-platform", 100000),
            ("factory-control", 50000),
            ("workload-standard", 20000),
            ("factory-delivery", 10000),
            ("factory-elastic", 1000),
        ],
        strict=True,
    ):
        assert resource["kind"] == "PriorityClass"
        assert resource["metadata"]["name"] == name
        annotations = resource["metadata"]["annotations"]
        assert annotations["argocd.argoproj.io/sync-wave"] == "-10"
        assert (
            annotations["argocd.argoproj.io/sync-options"] == "Prune=false,Delete=false"
        )
        assert resource["value"] == value
        assert resource["globalDefault"] is False
        assert resource["preemptionPolicy"] == (
            "Never" if name == "factory-elastic" else "PreemptLowerPriority"
        )


def test_factory_has_no_second_owner_and_control_pods_outrank_workers():
    root = WORKSPACE / "projects/factory"
    rendered = subprocess.check_output(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "factory",
            root / "chart",
            "-n",
            "factory",
            "-f",
            root / "deploy/values.yaml",
        ],
        text=True,
    )
    docs = [doc for doc in yaml.safe_load_all(rendered) if doc]
    assert not any(doc["kind"] == "PriorityClass" for doc in docs)
    pods = {
        doc["metadata"]["name"]: doc["spec"]["template"]["spec"]["priorityClassName"]
        for doc in docs
        if doc["kind"] in ("Deployment", "StatefulSet")
    }
    assert pods.pop("factory-push-guard") == CLASS
    assert {
        "author-apply",
        "temporal-server",
        "factory-ci-attester",
        "factory-broker",
    } <= pods.keys()
    assert set(pods.values()) == {"factory-control"}


def test_worker_priorities():
    pools = {
        doc["metadata"]["name"]: doc["spec"]["template"]["priorityClassName"]
        for path in (FACTORY / "substrate/gvisor-fork").glob("*-pool.yaml")
        for doc in yaml.safe_load_all(path.read_text())
        if doc and doc["kind"] == "WorkerPool"
    }
    assert pools == {
        "reviewer-v2-systrap": "workload-standard",
        **dict.fromkeys(
            (
                "arbiter-v2",
                "bazel-rbe",
                "code-runner",
                "coder-v2",
                "coder-v2-systrap",
                "orchestrator-v2",
                "planner-v2",
            ),
            "factory-delivery",
        ),
        **dict.fromkeys(
            (
                "evaluator-v2",
                "replay-evaluator-v2",
                "fable-v2",
                "gvisor-fork",
                "intsec-v2",
                "memory-audit-v2",
                "pilot-systrap",
                "storyboard-agent-v2",
            ),
            "factory-elastic",
        ),
    }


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
